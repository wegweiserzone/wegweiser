package zonefile_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/wegweiserzone/wegweiser/internal/zone"
	"github.com/wegweiserzone/wegweiser/internal/zonefile"
)

// A file with everything RFC 1035 §5 allows a real one to carry: $ORIGIN and
// $TTL, an SOA spread over lines in parentheses, comments, "@" for the apex,
// relative owner names, an owner left off to continue the previous one, and a
// class left off to take IN.
const realistic = `
$ORIGIN example.com.
$TTL 3600

@	IN	SOA	ns1.example.com. hostmaster.example.com. (
			2026081801 ; serial
			7200       ; refresh
			900        ; retry
			1209600    ; expire
			3600 )     ; negative caching

@		IN	NS	ns1.example.com.
		IN	NS	ns2.example.com.
@		IN	MX	10 mail.example.com.

ns1		IN	A	192.0.2.1
ns2		IN	A	192.0.2.2
www		60	IN	A	192.0.2.10
www			IN	AAAA	2001:db8::10
mail		IN	A	192.0.2.20
txt		IN	TXT	"one" "two"
alias		IN	CNAME	www
`

func TestParse(t *testing.T) {
	t.Parallel()

	got, err := zonefile.Parse(strings.NewReader(realistic), zonefile.Options{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	if got.Origin.String() != "example.com." {
		t.Errorf("origin = %q, want the name the SOA sits at", got.Origin)
	}

	t.Run("the SOA becomes the zone's settings", func(t *testing.T) {
		if got.SOA.NS.String() != "ns1.example.com." || got.SOA.Mbox.String() != "hostmaster.example.com." {
			t.Errorf("SOA = %+v, want the names from the file", got.SOA)
		}
		// docs/decisions/ D2: an import seeds from this rather than
		// resetting it, so it has to survive the read.
		if got.SOA.Serial.Uint32() != 2026081801 {
			t.Errorf("serial = %d, want the one in the file", got.SOA.Serial.Uint32())
		}
		if got.SOA.Refresh != 7200 || got.SOA.Retry != 900 ||
			got.SOA.Expire != 1209600 || got.SOA.Minimum != 3600 {
			t.Errorf("timers = %+v, want the ones in the file", got.SOA)
		}
		if got.SOA.TTL != 3600 {
			t.Errorf("SOA TTL = %d, want the $TTL default of 3600", got.SOA.TTL)
		}
	})

	t.Run("the SOA is not among the records", func(t *testing.T) {
		// It is the zone's own settings, not a record somebody edits.
		for _, r := range got.Records {
			if r.Type == zone.TypeSOA {
				t.Fatalf("an SOA came back as a record: %s", r)
			}
		}
	})

	t.Run("every line becomes a record", func(t *testing.T) {
		want := []string{
			"example.com.\t3600\tIN\tNS\tns1.example.com.",
			"example.com.\t3600\tIN\tNS\tns2.example.com.",
			"example.com.\t3600\tIN\tMX\t10 mail.example.com.",
			"ns1.example.com.\t3600\tIN\tA\t192.0.2.1",
			"ns2.example.com.\t3600\tIN\tA\t192.0.2.2",
			"www.example.com.\t60\tIN\tA\t192.0.2.10",
			"www.example.com.\t3600\tIN\tAAAA\t2001:db8::10",
			"mail.example.com.\t3600\tIN\tA\t192.0.2.20",
			`txt.example.com.	3600	IN	TXT	"one" "two"`,
			"alias.example.com.\t3600\tIN\tCNAME\twww.example.com.",
		}
		if len(got.Records) != len(want) {
			t.Fatalf("read %d records, want %d:\n%s", len(got.Records), len(want), lines(got.Records))
		}
		for i, w := range want {
			if g := got.Records[i].String(); g != w {
				t.Errorf("record %d\n  got  %q\n  want %q", i, g, w)
			}
		}
	})

	t.Run("the records carry no zone identifier yet", func(t *testing.T) {
		// A file does not know which zone row it will land in, and minting one
		// here would be a second place that invents identifiers.
		for _, r := range got.Records {
			if r.ZoneID != "" || r.ID != "" {
				t.Fatalf("a record arrived with identifiers: %+v", r)
			}
		}
	})
}

func TestParseRefusals(t *testing.T) {
	t.Parallel()

	const soa = "@ IN SOA ns1.example.com. hostmaster.example.com. 1 7200 900 1209600 3600\n" +
		"@ IN NS ns1.example.com.\n"

	for _, tc := range []struct {
		name string
		in   string
		says string
	}{
		{
			name: "no SOA at all",
			in:   "$ORIGIN example.com.\nwww IN A 192.0.2.1\n",
			says: "fragment",
		},
		{
			name: "two SOAs",
			in:   "$ORIGIN example.com.\n" + soa + soa,
			says: "more than one SOA",
		},
		{
			name: "a record outside the zone the SOA names",
			in:   "$ORIGIN example.com.\n" + soa + "www.example.net. IN A 192.0.2.1\n",
			says: "lies outside",
		},
		{
			name: "$INCLUDE, which would read this server's filesystem",
			in:   "$ORIGIN example.com.\n" + soa + "$INCLUDE /etc/passwd\n",
			says: "",
		},
		{
			name: "an SOA written by hand as a record",
			in: "$ORIGIN example.com.\n" + soa +
				"sub IN SOA ns1.example.com. hostmaster.example.com. 1 7200 900 1209600 3600\n",
			says: "more than one SOA",
		},
		{
			name: "data that is not that type",
			in:   "$ORIGIN example.com.\n" + soa + "www IN A not-an-address\n",
			says: "",
		},
		{
			name: "a signed zone, which this server cannot maintain",
			in: "$ORIGIN example.com.\n" + soa +
				"www IN RRSIG A 8 3 3600 20260901000000 20260801000000 1234 example.com. AAAA\n",
			says: "",
		},
		{
			name: "a line cut off after the type",
			in:   "$ORIGIN example.com.\n" + soa + "; fine so far\n_443._tcp 60 IN TLSA ; the rest\n",
			says: "5: the TLSA record has no data",
		},
		{
			name: "a file cut off after the type",
			in:   "$ORIGIN example.com.\n" + soa + "www 60 A 192.0.2.1\n\tCAA",
			says: "5: the CAA record has no data",
		},
		{
			name: "a mistake behind an IPSECKEY",
			in:   "$ORIGIN example.com.\n" + soa + "a 60 IPSECKEY 10 1 2 192.0.2.38 AQID\nwww 60 A nonsense\n",
			says: "5:",
		},
		{
			name: "a $GENERATE as long as a file",
			in:   "$ORIGIN example.com.\n" + soa + "$GENERATE 1-2 h$ TXT (\n" + strings.Repeat("x ;\n", 200_000) + ")\n",
			says: "octets long at most",
		},
		{
			name: "a small file that makes a lot of data",
			in:   "$ORIGIN example.com.\n" + soa + "$GENERATE 1-65535 h$ TXT" + strings.Repeat(" "+strings.Repeat("x", 250), 12) + "\n",
			says: "64 MiB",
		},
		{
			name: "an empty file",
			in:   "",
			says: "fragment",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := zonefile.Parse(strings.NewReader(tc.in), zonefile.Options{})
			if err == nil {
				t.Fatalf("parsed %d records, want a refusal", len(got.Records))
			}
			if !errors.Is(err, zone.ErrInvalid) {
				t.Errorf("error = %v, want it to wrap ErrInvalid", err)
			}
			if tc.says != "" && !strings.Contains(err.Error(), tc.says) {
				t.Errorf("error = %q, want it to mention %q", err, tc.says)
			}
			if strings.Contains(err.Error(), "dns:") {
				t.Errorf("error = %q, names a library the operator never chose", err)
			}
		})
	}
}

func TestParseOptions(t *testing.T) {
	t.Parallel()

	t.Run("an origin supplied for a file that sets none", func(t *testing.T) {
		const rel = "@ IN SOA ns1 hostmaster 1 7200 900 1209600 3600\n" +
			"@ IN NS ns1\nwww IN A 192.0.2.1\n"

		got, err := zonefile.Parse(strings.NewReader(rel), zonefile.Options{
			Origin:     zone.MustParseName("example.com."),
			DefaultTTL: 300,
		})
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if got.Origin.String() != "example.com." {
			t.Errorf("origin = %q", got.Origin)
		}
		if got.Records[1].Name.String() != "www.example.com." {
			t.Errorf("relative name became %q", got.Records[1].Name)
		}
		if got.Records[1].TTL != 300 {
			t.Errorf("ttl = %d, want the supplied default", got.Records[1].TTL)
		}
	})

	t.Run("a file that expands past the bound", func(t *testing.T) {
		// $GENERATE is thirty octets and can become sixteen million records,
		// so the bound is on what a file becomes rather than on its length.
		const gen = "$ORIGIN example.com.\n" +
			"@ IN SOA ns1.example.com. hostmaster.example.com. 1 7200 900 1209600 3600\n" +
			"@ IN NS ns1.example.com.\n" +
			"$GENERATE 1-5000 host-$ IN A 192.0.2.1\n"

		if _, err := zonefile.Parse(strings.NewReader(gen), zonefile.Options{MaxRecords: 100}); err == nil {
			t.Fatal("a file past the bound was read in full")
		}

		got, err := zonefile.Parse(strings.NewReader(gen), zonefile.Options{MaxRecords: 10000})
		if err != nil {
			t.Fatalf("parse within the bound: %v", err)
		}
		if len(got.Records) != 5001 {
			t.Errorf("read %d records, want the NS and five thousand generated", len(got.Records))
		}
	})
}

// RFC 2308 §4: $TTL is for every record after it that names none, and the ones
// $GENERATE makes are records like any other.
func TestGenerateTakesTheTTLInForce(t *testing.T) {
	t.Parallel()

	const soa = "@ 900 IN SOA ns1 hostmaster 1 7200 900 1209600 3600\n@ 900 IN NS ns1\n"
	tests := []struct {
		name, file string
		opts       zonefile.Options
		want       map[string]zone.TTL
	}{
		{
			name: "the file's $TTL",
			file: "$TTL 300 ; five minutes\n" + soa + "$GENERATE 1-2 h$ A 192.0.2.$\n",
			want: map[string]zone.TTL{"h1": 300, "h2": 300},
		},
		{
			name: "one with a unit, and a class on the line",
			file: "$ttl 2h\n" + soa + "$generate 1-1 h$ IN A 192.0.2.$\n",
			want: map[string]zone.TTL{"h1": 7200},
		},
		{
			name: "the line's own, before or after the class",
			file: "$TTL 300\n" + soa + "$GENERATE 1-1 a$ 60 A 192.0.2.$\n" +
				"$GENERATE 1-1 b$ 60 IN A 192.0.2.$\n$GENERATE 1-1 c$ IN 60 A 192.0.2.$\n",
			want: map[string]zone.TTL{"a1": 60, "b1": 60, "c1": 60},
		},
		{
			name: "a $TTL that changes on the way",
			file: "$TTL 300\n" + soa + "$GENERATE 1-1 a$ A 192.0.2.$\n$TTL 600\n$GENERATE 1-1 b$ A 192.0.2.$\n",
			want: map[string]zone.TTL{"a1": 300, "b1": 600},
		},
		{
			name: "the record before it, without a $TTL",
			file: soa + "www 120 IN A 192.0.2.9\n$GENERATE 1-1 h$ A 192.0.2.$\n",
			want: map[string]zone.TTL{"h1": 120},
		},
		{
			name: "the default a caller gives, without either",
			file: "$GENERATE 1-1 h$ A 192.0.2.$\n" + soa,
			opts: zonefile.Options{DefaultTTL: 450},
			want: map[string]zone.TTL{"h1": 450},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.opts.Origin = zone.MustParseName("example.com.")
			got, err := zonefile.Parse(strings.NewReader(tc.file), tc.opts)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			ttls := make(map[string]zone.TTL)
			for _, r := range got.Records {
				ttls[strings.TrimSuffix(r.Name.String(), ".example.com.")] = r.TTL
			}
			for name, want := range tc.want {
				if have, ok := ttls[name]; !ok || have != want {
					t.Errorf("%s has a TTL of %d (there %v), want %d", name, have, ok, want)
				}
			}
		})
	}
}

// What looks like a directive inside of quotes or parentheses is data.
func TestGenerateIsOnlyADirectiveWhereALineBegins(t *testing.T) {
	t.Parallel()

	const file = "$TTL 300\n@ IN SOA ns1 hostmaster 1 7200 900 1209600 3600\n@ IN NS ns1\n" +
		"text TXT \"one \\\" ; (\n$GENERATE 1-2 h$ A 192.0.2.$\n$TTL 5\"\nafter TXT ( ; \"\n\"x\" )\n" +
		"$GENERATE 1-1 h$ A 192.0.2.$\n"
	got, err := zonefile.Parse(strings.NewReader(file), zonefile.Options{Origin: zone.MustParseName("example.com.")})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(got.Records) != 4 {
		t.Fatalf("read %d records, want 4:\n%s", len(got.Records), lines(got.Records))
	}
	if text := got.Records[1].RData.String(); !strings.Contains(text, "h$ A 192.0.2.$") {
		t.Errorf("the text became %s", text)
	}
	if last := got.Records[3]; last.Name.String() != "h1.example.com." || last.TTL != 300 {
		t.Errorf("the generated record is %s with a TTL of %d, want h1 with 300", last.Name, last.TTL)
	}
}

func lines(recs []zone.Record) string {
	var b strings.Builder
	for i := range recs {
		b.WriteString("  ")
		b.WriteString(recs[i].String())
		b.WriteByte('\n')
	}
	return b.String()
}

// The library reads on past the end of an IPSECKEY.
func TestWhatFollowsAnIPSECKEYIsRead(t *testing.T) {
	t.Parallel()
	const head = "$ORIGIN example.com.\n$TTL 300\n@ IN SOA ns1.example.net. h.example.com. 1 7200 900 1209600 3600\n@ NS ns1.example.net.\n"
	for _, key := range []string{
		"a IPSECKEY 10 1 2 192.0.2.38 AQID\n",
		"a IPSECKEY 10 3 2 gw.example.com. AQID ; ours\r\n",
		"a IPSECKEY ( 10 1 2\n 192.0.2.38 ; (\n AQ ID )\n",
		"ipseckey TXT \"IPSECKEY\nand on\"\n",
	} {
		got, err := zonefile.Parse(strings.NewReader(head+key+key+"b A 192.0.2.7\n"), zonefile.Options{})
		if err != nil {
			t.Errorf("%q: %v", key, err)
			continue
		}
		if n := len(got.Records); n != 4 || got.Records[3].RData.String() != "192.0.2.7" || got.Records[1].Type == zone.TypeA {
			t.Errorf("%q: read %v", key, got.Records)
		}
	}
}

// What only looks like a line without data is none.
func TestALineWithDataIsNotTakenForOneWithout(t *testing.T) {
	t.Parallel()
	const head = "$ORIGIN example.com.\n$TTL 300\n@ IN SOA ns1.example.net. h.example.com. 1 7200 900 1209600 3600\n@ NS ns1.example.net.\n"
	for _, line := range []string{
		"a TXT TXT\n", "TXT TXT TXT\n", "a CNAME mx\n", "a TXT (\n TXT\n )\n", "a TXT \"\n MX\n\"\n",
		"$ORIGIN mx.example.com.\na TXT x\n", "a IN 60 NS a\n", "\n \na UID 0\n",
	} {
		if _, err := zonefile.Parse(strings.NewReader(head+line), zonefile.Options{}); err != nil {
			t.Errorf("%q: %v", line, err)
		}
	}
}
