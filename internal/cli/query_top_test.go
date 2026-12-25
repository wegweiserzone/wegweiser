package cli

import (
	"context"
	"encoding/json"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api"
	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/dns"
	"github.com/wegweiserzone/wegweiser/internal/traffic"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// askedServer is a server that was asked the queries given.
func askedServer(t *testing.T, events ...dns.Event) server {
	t.Helper()
	return newServer(t, func(cfg *api.Config) {
		ta, err := traffic.New(func(n zone.Name) (zone.Name, bool) {
			apex := zone.MustParseName("example.com.")
			return apex, n.IsSubDomainOf(apex)
		}, time.Now)
		if err != nil {
			t.Fatalf("new tally: %v", err)
		}
		ctx, stop := context.WithCancel(context.Background())
		t.Cleanup(stop)
		go ta.Run(ctx)
		for i := range events {
			ta.Observe(events[i])
		}
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			top, verr := ta.View("1h", 1)
			if verr != nil || time.Now().After(deadline) {
				t.Fatalf("the queries were never counted: %+v, %v", top, verr)
			}
			if top.Total == len(events) {
				break
			}
		}
		cfg.Traffic = ta
	})
}

func TestQueryTopListsWhoAskedForWhat(t *testing.T) {
	t.Parallel()
	loud := dns.Event{
		At: time.Now(), Client: netip.MustParseAddrPort("192.0.2.66:53"),
		Name: "nope.example.com.", Type: zone.TypeTXT, Rcode: 3,
	}
	other := loud
	other.Client, other.Name, other.Rcode = netip.MustParseAddrPort("192.0.2.1:53"), "elsewhere.invalid.", 5
	srv := askedServer(t, loud, loud, loud, other)

	out := mustRun(t, srv, "query", "top")
	if !strings.HasPrefix(out, "4 queries from ") || strings.Contains(out, "estimated") {
		t.Errorf("first line of\n%s\nwant four queries, counted one by one", out)
	}
	for _, want := range [][]string{
		{"NXDOMAIN", "3", "75.0%"},
		{"192.0.2.66", "3", "75.0%"},
		{"(no zone here)", "1", "25.0%"},
		{"nope.example.com.", "3"},
		{"192.0.2.66", "example.com.", "TXT", "NXDOMAIN", "3"},
	} {
		if lineWith(out, want...) == "" {
			t.Errorf("no line with %v in:\n%s", want, out)
		}
	}

	var got gen.TopQueries
	if err := json.Unmarshal([]byte(mustRun(t, srv, "query", "top", "--limit", "1", "--output", "json")), &got); err != nil {
		t.Fatalf("read the JSON: %v", err)
	}
	if len(got.Clients) != 1 || got.Clients[0].Value != "192.0.2.66" {
		t.Errorf("clients %+v, want the loudest alone", got.Clients)
	}

	for _, args := range [][]string{{"--range", "7d"}, {"--limit", "0"}} {
		if code, _, errOut := run(t, srv, append([]string{"query", "top"}, args...)...); code != ExitUsage {
			t.Errorf("%v: exit %d (%s), want a usage error", args, code, errOut)
		}
	}
}

func TestQueryTopOnAServerNobodyAsked(t *testing.T) {
	t.Parallel()
	out := mustRun(t, askedServer(t), "query", "top")
	if !strings.HasPrefix(out, "0 queries from ") || strings.Contains(out, "CLIENT") {
		t.Errorf("got\n%s\nwant one line and no empty tables", out)
	}
}
