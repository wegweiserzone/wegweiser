package cli

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api"
	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/certs"
	"github.com/wegweiserzone/wegweiser/internal/findings"
	"github.com/wegweiserzone/wegweiser/internal/store/sqlite"
	"github.com/wegweiserzone/wegweiser/internal/trends"
)

const gib = 1 << 30

// watchedServer is a server whose watcher has seen the points given, ten
// seconds apart, the last of them just now.
func watchedServer(t *testing.T, points ...trends.Point) server {
	t.Helper()
	return newServer(t, func(cfg *api.Config) {
		w, err := findings.Open(t.Context(), cfg.Store)
		if err != nil {
			t.Fatalf("open the findings: %v", err)
		}
		start := time.Now().Add(-time.Duration(len(points)) * 10 * time.Second)
		for i, p := range points {
			if err := w.Observe(t.Context(), start.Add(time.Duration(i)*10*time.Second), p); err != nil {
				t.Fatalf("observe: %v", err)
			}
		}
		cfg.Findings = w
	})
}

// diskRecovers is a disk that runs full for one point and recovers, with the
// certificate ten days from expiring throughout: a critical finding that
// ended five minutes ago, and a warning still open.
func diskRecovers() []trends.Point {
	points := []trends.Point{{"cert.days": 10, "storage.free_share": 1, "storage.free": gib / 2}}
	for range 31 {
		points = append(points, trends.Point{"cert.days": 10, "storage.free_share": 50, "storage.free": 50 * gib})
	}
	return points
}

// lineWith is the first line of out that holds every one of want.
func lineWith(out string, want ...string) string {
	for _, line := range strings.Split(out, "\n") {
		found := true
		for _, w := range want {
			found = found && strings.Contains(line, w)
		}
		if found {
			return line
		}
	}
	return ""
}

func TestFindingsCommandPrintsATable(t *testing.T) {
	t.Parallel()
	srv := watchedServer(t, diskRecovers()...)

	out := mustRun(t, srv, "findings")
	if header := strings.Join(lineOf(t, out, "SEVERITY"), " "); header != "SEVERITY STARTED ENDED SUMMARY" {
		t.Errorf("header = %q, want no member column on a single server", header)
	}
	if lineWith(out, "warn", "still", "The API certificate expires in 10 days") == "" {
		t.Errorf("no open warning for the certificate in:\n%s", out)
	}
	if line := lineWith(out, "crit", "free where the database is"); line == "" || strings.Contains(line, "still") {
		t.Errorf("no critical finding for the disk, ended, in:\n%s", out)
	}

	if out := mustRun(t, srv, "findings", "--since", "1m"); lineWith(out, "free where the database is") != "" {
		t.Errorf("--since 1m lists the disk that recovered five minutes ago:\n%s", out)
	}

	var got gen.ServerFindings
	if err := json.Unmarshal([]byte(mustRun(t, srv, "findings", "--output", "json")), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Verdict != gen.ServerFindingsVerdictWarn || len(got.Findings) != 2 {
		t.Errorf("json = %+v, want a warning verdict over both findings", got)
	}

	for _, since := range []string{"yesterday", "-1h"} {
		if code, _, _ := run(t, srv, "findings", "--since="+since); code != ExitUsage {
			t.Errorf("--since %s: exit code = %d, want %d", since, code, ExitUsage)
		}
	}
}

// The help names every rule it looks for, the cluster's among them (D61).
func TestFindingsHelpNamesTheLeaderContact(t *testing.T) {
	t.Parallel()
	if long := newFindingsCommand(&options{}).Long; !strings.Contains(long, "heard from its leader") {
		t.Errorf("weg findings --help leaves out the leader contact:\n%s", long)
	}
}

func TestFindingsCommandSaysWhenNothingIsWrong(t *testing.T) {
	t.Parallel()
	srv := watchedServer(t, trends.Point{"cert.days": 90})

	if out := mustRun(t, srv, "findings"); !strings.HasPrefix(out, "Nothing unusual since ") {
		t.Errorf("findings printed:\n%s", out)
	}
}

// weg status names what is wrong now, the worst first, and leaves out what
// has ended.
func TestStatusNamesOpenFindings(t *testing.T) {
	t.Parallel()
	// The certificate turns critical, and the disk, recovered from 1%, runs
	// low again: a warning newer than the critical finding.
	srv := watchedServer(t, append(diskRecovers(), trends.Point{"cert.days": 2, "storage.free_share": 8, "storage.free": 50 * gib})...)

	out := mustRun(t, srv, "status")
	crit := strings.Index(out, "crit  The API certificate expires in 2 days")
	warn := strings.Index(out, "warn  50.0 GiB free where the database is (8%)")
	if !strings.Contains(lineWith(out, "findings"), "crit") || crit < 0 || warn < crit {
		t.Errorf("weg status says:\n%s\nwant the critical certificate on the findings line, the disk below it", out)
	}
	if strings.Contains(out, "(1%)") {
		t.Errorf("weg status names a finding that has ended:\n%s", out)
	}

	var got struct {
		Findings []gen.ServerFinding `json:"findings"`
	}
	if err := json.Unmarshal([]byte(mustRun(t, srv, "status", "--output", "json")), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got.Findings) != 2 || got.Findings[0].Rule != "cert.expiring" {
		t.Errorf("weg status --output json has findings %+v, want the certificate, then the disk", got.Findings)
	}

	calm := watchedServer(t, trends.Point{"cert.days": 90})
	if line := lineWith(mustRun(t, calm, "status"), "findings"); !strings.Contains(line, "nothing unusual") {
		t.Errorf("with nothing wrong the findings line reads %q", line)
	}
}

// shortLivedCertificate is a key and a certificate for it that runs out in
// days, signed by a throwaway CA.
func shortLivedCertificate(t *testing.T, days int) (chain, key []byte) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "Test CA"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(0, 0, days),
		DNSNames:     []string{"ns1.example.com"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, k.Public(), ca)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
}

// TestServeKeepsFindings is the watcher wired into the binary: a certificate
// ten days from running out is found by itself, answered for, scraped, and
// kept when the server stops (D60).
//
// Not parallel: it shortens trendEvery, which every server in the package
// reads, and parallel tests start only once the serial ones are done.
func TestServeKeepsFindings(t *testing.T) {
	was := trendEvery
	trendEvery = 20 * time.Millisecond
	defer func() { trendEvery = was }()

	path := seedDatabase(t)
	func() {
		st, err := sqlite.Open(t.Context(), sqlite.Options{Path: path})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		m, err := certs.Open(t.Context(), st, "127.0.0.1:0", time.Now)
		if err != nil {
			t.Fatal(err)
		}
		chain, key := shortLivedCertificate(t, 10)
		if _, err := m.Upload(t.Context(), chain, key); err != nil {
			t.Fatalf("upload: %v", err)
		}
	}()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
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
		t.Fatalf("read the status: %v (stderr: %s)", err, stderr.String())
	}
	token := bootstrapToken(t, awaitStderr(t, &stderr, api.TokenPrefix))

	deadline := time.Now().Add(10 * time.Second)
	for !certificateFound(t, status.APIAddress, token) {
		if time.Now().After(deadline) {
			t.Fatal("the server never found the certificate running out")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := scrape(t, status.APIAddress, token); !strings.Contains(got,
		`weg_findings_active{rule="cert.expiring",severity="warn"} 1`) {
		t.Error("the scrape does not carry the open finding")
	}

	cancel()
	select {
	case code := <-done:
		if code != ExitOK {
			t.Fatalf("exit code = %d; stderr: %s", code, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not stop")
	}

	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rows, err := st.Findings(t.Context(), time.Time{})
	if err != nil || len(rows) != 1 || rows[0].Rule != "cert.expiring" {
		t.Errorf("the database holds %+v (%v) after a stop, want the certificate's finding", rows, err)
	}
}

// certificateFound is whether the server lists cert.expiring as open.
func certificateFound(t *testing.T, apiAddress, token string) bool {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		"http://"+apiAddress+"/api/v1/findings", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("get the findings: %v", err)
	}
	defer resp.Body.Close()
	var got gen.ServerFindings
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&got) != nil {
		t.Fatalf("the findings answered %d", resp.StatusCode)
	}
	for i := range got.Findings {
		if got.Findings[i].Rule == "cert.expiring" && got.Findings[i].Ended.IsNull() {
			return true
		}
	}
	return false
}
