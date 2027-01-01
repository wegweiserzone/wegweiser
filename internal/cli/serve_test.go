package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	wire "github.com/miekg/dns"

	"github.com/wegweiserzone/wegweiser/internal/api"
	"github.com/wegweiserzone/wegweiser/internal/id"
	"github.com/wegweiserzone/wegweiser/internal/store"
	"github.com/wegweiserzone/wegweiser/internal/store/sqlite"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// seedDatabase writes one zone with one record and returns the database path,
// so that a server started against it has something to answer with.
func seedDatabase(t *testing.T) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "weg.db")
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: path})
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	defer func() {
		if cerr := st.Close(); cerr != nil {
			t.Errorf("close the database: %v", cerr)
		}
	}()

	if merr := st.Migrate(t.Context()); merr != nil {
		t.Fatalf("migrate: %v", merr)
	}

	z, err := zone.NewZone(
		zone.MustParseName("example.com."),
		zone.DefaultSOA(
			zone.MustParseName("ns1.example.com."),
			zone.MustParseName("hostmaster.example.com."),
		),
	)
	if err != nil {
		t.Fatalf("build the zone: %v", err)
	}
	z.ID = zone.ZoneID(id.New())

	rec, err := zone.NewRecord(z.ID, zone.MustParseName("www.example.com."),
		zone.ClassIN, zone.TypeA, 300, "192.0.2.10")
	if err != nil {
		t.Fatalf("build the record: %v", err)
	}
	rec.ID = zone.RecordID(id.New())

	if err := st.Update(t.Context(), func(tx store.Tx) error {
		if cerr := tx.CreateZone(t.Context(), &z); cerr != nil {
			return cerr
		}
		return tx.InsertRecord(t.Context(), &rec)
	}); err != nil {
		t.Fatalf("seed the database: %v", err)
	}

	return path
}

// TestServe is the whole binary doing its job: a database on disk becomes a
// server on a socket that answers a real query, and a cancelled context brings
// it down again with a success code.
func TestServe(t *testing.T) {
	t.Parallel()

	path := seedDatabase(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// A pipe rather than a buffer, so the status can be read while the command
	// is still running, which is the whole point of a server command.
	pr, pw := io.Pipe()
	defer pr.Close()

	var stderr syncBuffer
	done := make(chan int, 1)
	go func() {
		code := Execute(ctx, []string{
			"serve", "--listen", "127.0.0.1:0", "--api-listen", "127.0.0.1:0",
			"--db", path, "--output", "json",
		}, pw, &stderr)
		pw.Close()
		done <- code
	}()

	var status serveStatus
	if err := json.NewDecoder(pr).Decode(&status); err != nil {
		t.Fatalf("read the status the server reports: %v (stderr: %s)", err, stderr.String())
	}

	if status.Zones != 1 || status.Records != 2 {
		t.Errorf("reported %d zones and %d records, want 1 and 2 (the record and its SOA)",
			status.Zones, status.Records)
	}
	if status.Database != path {
		t.Errorf("reported the database as %q, want %q", status.Database, path)
	}
	if _, port, err := net.SplitHostPort(status.Address); err != nil || port == "0" {
		t.Fatalf("reported the address as %q, which is not one that was bound", status.Address)
	}

	t.Run("it answers a query", func(t *testing.T) {
		got := ask(t, status.Address, "www.example.com.", zone.TypeA)
		if got.Rcode != wire.RcodeSuccess || !got.Authoritative {
			t.Errorf("rcode = %s, AA = %v, want NOERROR with AA set",
				wire.RcodeToString[got.Rcode], got.Authoritative)
		}
		if len(got.Answer) != 1 || !strings.Contains(got.Answer[0].String(), "192.0.2.10") {
			t.Errorf("answer = %v, want the seeded address", got.Answer)
		}
	})

	t.Run("the API is up and says it is serving", func(t *testing.T) {
		resp, err := http.Get("http://" + status.APIAddress + "/api/v1/healthz")
		if err != nil {
			t.Fatalf("get the health endpoint: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Errorf("status = %d, want 200", resp.StatusCode)
		}
		var health struct {
			Status  string `json:"status"`
			Zones   int    `json:"zones"`
			Records int    `json:"records"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
			t.Fatalf("decode the health document: %v", err)
		}
		if health.Status != "serving" || health.Zones != 1 {
			t.Errorf("health = %+v, want it serving one zone", health)
		}
	})

	t.Run("the first start shows an administrator token once", func(t *testing.T) {
		got := awaitStderr(t, &stderr, api.TokenPrefix)
		if n := strings.Count(got, api.TokenPrefix); n != 1 {
			t.Errorf("the token is shown %d times, want once:\n%s", n, got)
		}
	})

	t.Run("it denies a name the zone does not hold", func(t *testing.T) {
		if got := ask(t, status.Address, "nothere.example.com.", zone.TypeA); got.Rcode != wire.RcodeNameError {
			t.Errorf("rcode = %s, want NXDOMAIN", wire.RcodeToString[got.Rcode])
		}
	})

	// The query path, the metrics and the API are three packages that know
	// nothing about each other; what connects them is the wiring above, and
	// this is where a wire left unattached shows. It runs after the queries
	// above, but a query is counted after its response has been sent, so the
	// last one can still be on its way into the counters: it is scraped until
	// everything is there.
	t.Run("it exports what it has been doing", func(t *testing.T) {
		token := bootstrapToken(t, awaitStderr(t, &stderr, api.TokenPrefix))
		wants := []string{
			`weg_dns_queries_total{rcode="NOERROR",transport="udp",type="A"} 1`,
			`weg_dns_queries_total{rcode="NXDOMAIN",transport="udp",type="A"} 1`,
			// The snapshot gauges follow every publish, including the first
			// one at startup, which no write is responsible for.
			"weg_snapshot_zones 1",
			"weg_snapshot_records 2",
		}

		deadline := time.Now().Add(10 * time.Second)
		for {
			out := scrape(t, status.APIAddress, token)
			var missing []string
			for _, want := range wants {
				if !strings.Contains(out, want) {
					missing = append(missing, want)
				}
			}
			if len(missing) == 0 {
				return
			}
			if time.Now().After(deadline) {
				for _, want := range missing {
					t.Errorf("the exposition does not say %q", want)
				}
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	})

	cancel()

	select {
	case code := <-done:
		// A signal is how a server is meant to be stopped, so stopping is a
		// success. Anything else makes every restart look like a crash to
		// whatever supervises the process.
		if code != ExitOK {
			t.Errorf("exit code = %d, want %d; stderr: %s", code, ExitOK, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not stop after its context was cancelled")
	}

	if got := stderr.String(); !strings.Contains(got, "draining") {
		t.Errorf("stderr = %q, want it to say that it is stopping", got)
	}
}

// A member whose stored certificate cannot be read does not start, and says
// which flag gets it started; started with that flag, it serves on a new one
// (D55).
func TestServeStartsAgainAfterTheCertificateIsReset(t *testing.T) {
	t.Parallel()

	path := seedDatabase(t)
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: path})
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	if uerr := st.Update(t.Context(), func(tx store.Tx) error {
		return tx.PutNodeSetting(t.Context(), "tls", []byte("{not json"))
	}); uerr != nil {
		t.Fatalf("store unreadable state: %v", uerr)
	}
	if cerr := st.Close(); cerr != nil {
		t.Fatalf("close the database: %v", cerr)
	}
	args := []string{
		"serve", "--listen", "127.0.0.1:0", "--api-listen", "127.0.0.1:0",
		"--db", path, "--output", "json",
	}

	var stdout, stderr syncBuffer
	if code := Execute(t.Context(), args, &stdout, &stderr); code != ExitError {
		t.Fatalf("exit code = %d on unreadable state, want %d", code, ExitError)
	}
	if !strings.Contains(stderr.String(), "weg serve --reset-certificate") {
		t.Errorf("stderr = %q, want it to name the way out", stderr.String())
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pr, pw := io.Pipe()
	defer pr.Close()
	var again syncBuffer
	done := make(chan int, 1)
	go func() {
		code := Execute(ctx, append(args, "--reset-certificate"), pw, &again)
		pw.Close()
		done <- code
	}()

	var status serveStatus
	if derr := json.NewDecoder(pr).Decode(&status); derr != nil {
		t.Fatalf("the server did not start after a reset: %v (stderr: %s)", derr, again.String())
	}
	// Nothing reads stdout from here on; a closed pipe keeps a late write from
	// blocking the server's shutdown.
	pr.Close()
	cancel()
	select {
	case code := <-done:
		if code != ExitOK {
			t.Errorf("exit code = %d after a reset, want %d (stderr: %s)", code, ExitOK, again.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not stop after its context was cancelled")
	}
}

// A reset started where no member has run, such as a shell whose environment
// finds a database the service does not use, fails and names that database
// rather than report success (D58). Not parallel: t.Setenv.
func TestServeRefusesAResetWhereNoMemberHasRun(t *testing.T) {
	for _, tc := range []struct {
		name, value, want string
	}{
		{"nothing stored", "1", "holds no certificate"},
		{"a value that is not a yes or no", "maybe", "WEG_RESET_CERTIFICATE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WEG_RESET_CERTIFICATE", tc.value)
			path := filepath.Join(t.TempDir(), "weg.db")
			// A reset that is not refused lets the server start; the deadline
			// turns that into a failure instead of a hung test.
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			var stdout, stderr syncBuffer
			args := []string{"serve", "--listen", "127.0.0.1:0", "--api-listen", "127.0.0.1:0", "--db", path}
			if code := Execute(ctx, args, &stdout, &stderr); code == ExitOK {
				t.Fatalf("exit code = %d, want a failure", code)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("stderr = %q, want it to say %q", stderr.String(), tc.want)
			}
			if tc.value == "1" && !strings.Contains(stderr.String(), path) {
				t.Errorf("stderr = %q, want it to name the database %s", stderr.String(), path)
			}
		})
	}
}

// TestServeReportsAnUnusableDatabase checks that a server which cannot start
// says why and fails, rather than coming up with nothing to answer.
func TestServeReportsAnUnusableDatabase(t *testing.T) {
	t.Parallel()

	var stdout, stderr syncBuffer
	code := Execute(t.Context(), []string{
		"serve", "--listen", "127.0.0.1:0", "--api-listen", "127.0.0.1:0",
		"--db", filepath.Join(t.TempDir(), "no", "such", "weg.db"),
	}, &stdout, &stderr)

	if code != ExitError {
		t.Errorf("exit code = %d, want %d", code, ExitError)
	}
	if stdout.String() != "" {
		t.Errorf("a server that never started reported %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "weg:") {
		t.Errorf("stderr = %q, want it to name the failure", stderr.String())
	}
}

// The token of a first start is shown once, so a start that fails before it gets
// that far must not have made one: nobody would ever have seen it.
func TestAFailedFirstStartLeavesTheTokenToTheNext(t *testing.T) {
	t.Parallel()

	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	path := filepath.Join(t.TempDir(), "weg.db")

	var stdout, stderr syncBuffer
	if code := Execute(t.Context(), []string{
		"serve", "--listen", "127.0.0.1:0", "--api-listen", held.Addr().String(), "--db", path,
	}, &stdout, &stderr); code != ExitError {
		t.Fatalf("exit code = %d, want %d; stderr: %s", code, ExitError, stderr.String())
	}

	_, second := serving(t, "--db", path)
	awaitStderr(t, second, api.TokenPrefix)
}

// TestServeRejectsAnUnusableAddress checks that a listen address which cannot
// be bound is a failure and not a server that quietly answers nothing.
func TestServeRejectsAnUnusableAddress(t *testing.T) {
	t.Parallel()

	var stdout, stderr syncBuffer
	code := Execute(t.Context(), []string{
		"serve", "--listen", "127.0.0.1:not-a-port", "--api-listen", "127.0.0.1:0",
		"--db", seedDatabase(t),
	}, &stdout, &stderr)

	if code != ExitError {
		t.Errorf("exit code = %d, want %d", code, ExitError)
	}
	if stdout.String() != "" {
		t.Errorf("a server that never started reported %q", stdout.String())
	}
}

// ask sends one query over UDP and returns the response.
func ask(t *testing.T, addr, name string, qtype zone.RRType) *wire.Msg {
	t.Helper()

	m := new(wire.Msg)
	m.SetQuestion(name, uint16(qtype))
	query, err := m.Pack()
	if err != nil {
		t.Fatalf("pack the query: %v", err)
	}

	conn, err := net.Dial("udp", addr)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	defer conn.Close()
	if err = conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	if _, err = conn.Write(query); err != nil {
		t.Fatalf("write the query: %v", err)
	}
	buf := make([]byte, 4096)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("read the response: %v", err)
	}

	got := new(wire.Msg)
	if err := got.Unpack(buf[:n]); err != nil {
		t.Fatalf("the response does not parse: %v", err)
	}
	return got
}

// syncBuffer collects output that is written from more than one goroutine. The
// server reports faults from every reader it has, so an ordinary buffer here
// would be a data race rather than a convenience.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// awaitStderr waits for text a running command has yet to write.
//
// weg serve prints its status to standard output and the bootstrap token to
// standard error after it, and a test reading the status is released by the
// first of the two. Asserting on the second without waiting asks one goroutine
// about work another has not necessarily done, and CI has seen it come back
// empty while the server was already answering queries.
func awaitStderr(t *testing.T, stderr *syncBuffer, want string) string {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)
	for {
		got := stderr.String()
		if strings.Contains(got, want) {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("waited for %q on standard error; it held:\n%s", want, got)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestServeLogsAreStructured checks that the fault stream follows --output.
// A flag that asks for something a script can read should not be contradicted
// by the stream the faults come out on.
func TestServeLogsAreStructured(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		format string
		check  func(t *testing.T, line string)
	}{
		{
			format: "text",
			check: func(t *testing.T, line string) {
				// logfmt: what journald and every log shipper reads unaided.
				if !strings.Contains(line, "level=INFO") || !strings.Contains(line, "msg=") {
					t.Errorf("line = %q, want logfmt with a level and a message", line)
				}
			},
		},
		{
			format: "json",
			check: func(t *testing.T, line string) {
				var event map[string]any
				if err := json.Unmarshal([]byte(line), &event); err != nil {
					t.Fatalf("line = %q, want JSON: %v", line, err)
				}
				if event["level"] != "INFO" || event["msg"] == "" {
					t.Errorf("event = %v, want a level and a message", event)
				}
				if _, ok := event["time"]; !ok {
					t.Error("the event carries no timestamp")
				}
			},
		},
	} {
		t.Run(tc.format, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			// A pipe, so that the run can be stopped once it is up rather than
			// after a timeout.
			pr, pw := io.Pipe()
			defer pr.Close()

			var stderr syncBuffer
			done := make(chan int, 1)
			go func() {
				code := Execute(ctx, []string{
					"serve", "--listen", "127.0.0.1:0", "--api-listen", "127.0.0.1:0",
					"--db", seedDatabase(t), "--output", tc.format,
				}, pw, &stderr)
				pw.Close()
				done <- code
			}()

			if _, err := bufio.NewReader(pr).ReadString('\n'); err != nil {
				t.Fatalf("the server never reported that it was up: %v (stderr: %s)",
					err, stderr.String())
			}
			cancel()
			if code := <-done; code != ExitOK {
				t.Fatalf("exit code = %d; stderr: %s", code, stderr.String())
			}

			// The shutdown notice is the one event every run produces.
			var line string
			for _, l := range strings.Split(strings.TrimSpace(stderr.String()), "\n") {
				if strings.Contains(l, "draining") {
					line = l
				}
			}
			if line == "" {
				t.Fatalf("stderr = %q, want the shutdown event in it", stderr.String())
			}
			tc.check(t, line)
		})
	}
}

// bootstrapToken picks the administrator token out of what the first start
// printed. It is shown once and never again (docs/decisions/ D5), so this is
// the only place a test of a real process can get one.
func bootstrapToken(t *testing.T, printed string) string {
	t.Helper()

	i := strings.Index(printed, api.TokenPrefix)
	if i < 0 {
		t.Fatalf("no token in %q", printed)
	}
	tok := printed[i:]
	if j := strings.IndexFunc(tok, func(r rune) bool { return r == ' ' || r == '\n' || r == '\t' }); j >= 0 {
		tok = tok[:j]
	}
	return tok
}

// scrape reads the metrics endpoint the way a monitoring system would.
func scrape(t *testing.T, apiAddr, token string) string {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		"http://"+apiAddr+"/api/v1/metrics", http.NoBody)
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("scrape: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the exposition: %v", err)
	}
	return string(body)
}

func TestTheAPIAddressIsHTTPSUnlessLoopback(t *testing.T) {
	t.Parallel()
	for addr, want := range map[string]string{
		"127.0.0.1:8053": "http://127.0.0.1:8053",
		"[::1]:8053":     "http://[::1]:8053",
		"10.0.0.5:8053":  "https://10.0.0.5:8053",
		"0.0.0.0:8053":   "http://127.0.0.1:8053",
		// What a listener on 0.0.0.0 reports, since Go binds every wildcard
		// address dual-stack, and which answers on 127.0.0.1 as well.
		"[::]:8053":         "http://127.0.0.1:8053",
		"[2001:db8::1]:443": "https://[2001:db8::1]:443",
	} {
		if got := apiURLFor(addr); got != want {
			t.Errorf("apiURLFor(%q) = %q, want %q", addr, got, want)
		}
	}
}

// A first start given the hash of a token made elsewhere takes that token and
// prints none; a server that has one already ignores the hash (D69).
func TestServeTakesTheHashOfTheFirstToken(t *testing.T) {
	t.Parallel()
	db := filepath.Join(t.TempDir(), "weg.db")
	secret := api.TokenPrefix + strings.Repeat("a1", 21)

	accepted := func(status serveStatus, token string) bool {
		var out, errOut syncBuffer
		return Execute(t.Context(), []string{"token", "list", "--server", status.APIAddress, "--token", token}, &out, &errOut) == ExitOK
	}
	t.Run("the first start", func(t *testing.T) {
		status, stderr := serving(t, "--db", db, "--first-token-hash", api.HashToken(secret).String())
		if !accepted(status, secret) {
			t.Error("the token whose hash was given does not sign in")
		}
		if strings.Contains(stderr.String(), api.TokenPrefix) {
			t.Errorf("a token was printed:\n%s", stderr.String())
		}
	})
	t.Run("a later one", func(t *testing.T) {
		other := api.TokenPrefix + strings.Repeat("b2", 21)
		status, _ := serving(t, "--db", db, "--first-token-hash", api.HashToken(other).String())
		if accepted(status, other) || !accepted(status, secret) {
			t.Error("a server that has a token took another one")
		}
	})
	t.Run("the token itself", func(t *testing.T) {
		var out, errOut syncBuffer
		code := Execute(t.Context(), []string{"serve", "--db", db, "--first-token-hash", secret}, &out, &errOut)
		if code == ExitOK || strings.Contains(errOut.String(), secret) {
			t.Errorf("exit code %d, stderr %q; want it refused and not repeated", code, errOut.String())
		}
	})
}

// A watcher has no reason to leave, so the server ends the live view itself when
// it stops, rather than wait for it and call that a failure.
func TestServeStopsWhileSomebodyWatches(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var watching *http.Response
	t.Run("serving", func(t *testing.T) { // which stops the server at its end
		status, stderr := serving(t, "--db", filepath.Join(t.TempDir(), "weg.db"))
		token := bootstrapToken(t, awaitStderr(t, stderr, api.TokenPrefix))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet,
			"http://"+status.APIAddress+"/api/v1/queries/stream", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if watching, err = http.DefaultClient.Do(req); err != nil {
			t.Fatal(err)
		}
		if watching.StatusCode != http.StatusOK {
			t.Errorf("status %d, want 200", watching.StatusCode)
		}
	})
	if watching == nil {
		return
	}
	defer watching.Body.Close()
	if _, err := io.Copy(io.Discard, watching.Body); err != nil {
		t.Errorf("the stream was cut off rather than ended: %v", err)
	}
}

// What a request begins with is kept while its connection is open, so it is kept
// small, whether it comes as the method or as a header.
func TestServeRefusesARequestWithAHugeBeginning(t *testing.T) {
	t.Parallel()
	status, _ := serving(t, "--db", filepath.Join(t.TempDir(), "weg.db"))
	huge := strings.Repeat("A", 100<<10)
	for name, request := range map[string]string{
		"method": huge + " /api/v1/zones HTTP/1.1\r\nHost: x\r\n\r\n",
		"header": "GET /api/v1/zones HTTP/1.1\r\nHost: x\r\nX-Huge: " + huge + "\r\n\r\n",
	} {
		conn, err := net.Dial("tcp", status.APIAddress)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		if derr := conn.SetDeadline(time.Now().Add(10 * time.Second)); derr != nil {
			t.Fatal(derr)
		}
		go io.WriteString(conn, request) //nolint:errcheck // refused before all of it is read
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
			t.Errorf("a huge %s: status %d, want 431", name, resp.StatusCode)
		}
	}
}
