package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/apply"
	"github.com/wegweiserzone/wegweiser/internal/cli/output"
	"github.com/wegweiserzone/wegweiser/internal/suggest"
)

// reversePolicies are the values the reverse conflict policy accepts, in the
// order docs/decisions/ D3 argues them.
var reversePolicies = []string{
	string(gen.ReverseConflictPolicyFirstWins), string(gen.ReverseConflictPolicyLastWins), string(gen.ReverseConflictPolicyMulti), string(gen.ReverseConflictPolicyReject),
}

// serverSettings is what the commands here report.
type serverSettings struct {
	ReverseConflictPolicy string   `json:"reverseConflictPolicy"`
	TransferAllow         []string `json:"transferAllow"`
	NotifyTargets         []string `json:"notifyTargets"`
	Resolvers             []string `json:"resolvers"`
	Proxies               []string `json:"proxies"`
}

func newSettingsCommand(opts *options) *cobra.Command {
	f := clientFlags{opts: opts}

	cmd := &cobra.Command{
		Use:   "settings",
		Short: "Read and change what this server does by default",
		Long: "Server-wide settings.\n\n" +
			"These are the defaults a zone that says nothing about itself inherits.\n" +
			"They live in the database rather than in the configuration file, so\n" +
			"every client reaches them and a change takes effect on the next write\n" +
			"without a restart.",
		Args: usageArgs(cobra.NoArgs),
		Example: "  weg settings show\n" +
			"  weg settings set --transfer-allow 192.0.2.0/24",
		RunE: func(c *cobra.Command, _ []string) error { return c.Help() },
	}
	f.register(cmd)
	cmd.AddCommand(newSettingsShowCommand(opts, &f))
	cmd.AddCommand(newSettingsSetCommand(opts, &f))
	return cmd
}

func newSettingsShowCommand(opts *options, f *clientFlags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "show",
		Short: "Print the settings in force",
		Long: "Print the server-wide settings in force: what happens when an address\n" +
			"already answers with another name, who may transfer a zone, who is told\n" +
			"when one changes, and which resolvers and reverse proxies in front are\n" +
			"trusted to say which client they ask for.",
		Args:    usageArgs(cobra.NoArgs),
		Example: "  weg settings show\n  weg settings show --output json",

		RunE: func(c *cobra.Command, _ []string) error {
			return runSettingsShow(c.Context(), opts, f)
		},
	}
	return cmd
}

func runSettingsShow(ctx context.Context, opts *options, f *clientFlags) error {
	client, err := f.client()
	if err != nil {
		return err
	}

	resp, err := client.GetSettingsWithResponse(ctx)
	if err != nil {
		return err
	}
	if resp.JSON200 == nil {
		return apiError(resp.HTTPResponse.StatusCode, resp.Body)
	}
	return printSettings(opts, *resp.JSON200)
}

func newSettingsSetCommand(opts *options, f *clientFlags) *cobra.Command {
	var (
		policy    string
		allow     []string
		notify    []string
		resolvers []string
		proxies   []string
	)

	cmd := &cobra.Command{
		Use:   "set",
		Short: "Change a setting",
		Long: "Change what this server does when nobody has said otherwise.\n\n" +
			"Only what is named on the command line changes; everything else is\n" +
			"left as it was. A list is replaced whole, so name what is to stay on\n" +
			"it. The settings as they stand afterwards are printed, so a change can\n" +
			"be read back without a second command.",
		Args: usageArgs(cobra.NoArgs),
		Example: "  weg settings set --reverse-conflict-policy last-wins\n" +
			"  weg settings set --transfer-allow 192.0.2.0/24,2001:db8::/32\n" +
			"  weg settings set --transfer-allow \"\"   # nobody, which is where a server starts\n" +
			"  weg settings set --notify 192.0.2.53,198.51.100.53\n" +
			"  weg settings set --notify \"192.0.2.53 key:secondary.example.com.\"\n" +
			"  weg settings set --resolvers 127.0.0.1,::1   # Unbound on this machine\n" +
			"  weg settings set --proxies 10.0.0.5   # Caddy, nginx or Traefik on another one",

		RunE: func(c *cobra.Command, _ []string) error {
			// A pointer says "the caller named this", which is what the API
			// means by a field being present. An empty transfer list is a
			// value, not an omission.
			var (
				setPolicy    *string
				setAllow     *[]string
				setNotify    *[]string
				setResolvers *[]string
				setProxies   *[]string
			)
			if c.Flags().Changed("reverse-conflict-policy") {
				setPolicy = &policy
			}
			if c.Flags().Changed("transfer-allow") {
				setAllow = &allow
			}
			if c.Flags().Changed("notify") {
				setNotify = &notify
			}
			if c.Flags().Changed("resolvers") {
				setResolvers = &resolvers
			}
			if c.Flags().Changed("proxies") {
				setProxies = &proxies
			}
			if setPolicy == nil && setAllow == nil && setNotify == nil && setResolvers == nil && setProxies == nil {
				return errors.New("nothing to change: name a setting, or see `weg settings show`")
			}
			return runSettingsSet(c.Context(), opts, f, setPolicy, setAllow, setNotify, setResolvers, setProxies)
		},
	}
	cmd.Flags().StringVar(&policy, "reverse-conflict-policy", "",
		"what to do when an address already answers with another name: "+
			strings.Join(reversePolicies, ", "))
	registerFlagCompletion(cmd, "reverse-conflict-policy", completeStatic(reversePolicies...))
	cmd.Flags().StringSliceVar(&allow, "transfer-allow", nil,
		"who may transfer a zone, whole or incrementally, "+
			"as `addresses`, CIDR prefixes or key:NAME; empty is nobody. Takes the admin scope")
	cmd.Flags().StringSliceVar(&notify, "notify", nil,
		"who is told when a zone changes, as `addresses` with an optional port and "+
			"an optional key:NAME after each; empty is nobody")
	cmd.Flags().StringSliceVar(&resolvers, "resolvers", nil,
		"the resolvers in front that are trusted to say which client they ask for, "+
			"as `addresses` or CIDR prefixes; empty is nobody")
	cmd.Flags().StringSliceVar(&proxies, "proxies", nil,
		"the reverse proxies in front of the API and the web interface that are trusted "+
			"to say which client they ask for, and may reach this server over plain HTTP, "+
			"as `addresses` or CIDR prefixes; empty is nobody. Takes the admin scope")
	return cmd
}

func runSettingsSet(
	ctx context.Context, opts *options, f *clientFlags,
	policy *string, allow, notify, resolvers, proxies *[]string,
) error {
	var body gen.UpdateSettingsJSONRequestBody

	if policy != nil {
		// Refused here as well as by the server, so that a typo costs a message
		// rather than a round trip and a schema error naming a JSON field.
		if !validPolicy(*policy) {
			return usageError{fmt.Errorf("unknown reverse conflict policy %q: it is one of %s%s",
				*policy, strings.Join(reversePolicies, ", "), suggest.DidYouMean(*policy, reversePolicies))}
		}
		p := gen.ReverseConflictPolicy(*policy)
		body.ReverseConflictPolicy = &p
	}

	if allow != nil {
		parsed, perr := apply.ParseTransferAllow(*allow)
		if perr != nil {
			return perr
		}
		text := apply.TransferAllowText(parsed)
		body.TransferAllow = &text
	}

	if notify != nil {
		parsed, perr := apply.ParseNotifyTargets(*notify)
		if perr != nil {
			return perr
		}
		text := apply.NotifyTargetsText(parsed)
		body.NotifyTargets = &text
	}

	if resolvers != nil {
		parsed, perr := apply.ParseAddresses(*resolvers)
		if perr != nil {
			return perr
		}
		text := apply.AddressesText(parsed)
		body.Resolvers = &text
	}

	if proxies != nil {
		parsed, perr := apply.ParseAddresses(*proxies)
		if perr != nil {
			return perr
		}
		text := apply.AddressesText(parsed)
		body.Proxies = &text
	}

	client, err := f.client()
	if err != nil {
		return err
	}

	resp, err := client.UpdateSettingsWithResponse(ctx, body)
	if err != nil {
		return err
	}
	if resp.JSON200 == nil {
		return apiError(resp.HTTPResponse.StatusCode, resp.Body)
	}
	return printSettings(opts, *resp.JSON200)
}

// validPolicy reports whether v is one of the values D3 defines.
func validPolicy(v string) bool {
	for _, p := range reversePolicies {
		if v == p {
			return true
		}
	}
	return false
}

// printSettings renders the settings for both commands, so that setting one
// shows the same thing reading them does.
func printSettings(opts *options, s gen.Settings) error {
	got := serverSettings{
		ReverseConflictPolicy: string(s.ReverseConflictPolicy),
		TransferAllow:         s.TransferAllow,
		NotifyTargets:         s.NotifyTargets,
		Resolvers:             s.Resolvers,
		Proxies:               s.Proxies,
	}
	if got.Proxies == nil {
		got.Proxies = []string{}
	}
	if got.Resolvers == nil {
		got.Resolvers = []string{}
	}
	if got.TransferAllow == nil {
		got.TransferAllow = []string{}
	}
	if got.NotifyTargets == nil {
		got.NotifyTargets = []string{}
	}
	p := opts.Printer()
	return p.Print(got, func(w io.Writer) error {
		if _, werr := fmt.Fprintf(w, "reverse conflict policy  %s\n",
			got.ReverseConflictPolicy); werr != nil {
			return werr
		}
		who := p.Paint(output.ColorYellow, "nobody")
		if len(got.TransferAllow) > 0 {
			who = strings.Join(got.TransferAllow, ", ")
		}
		if _, werr := fmt.Fprintf(w, "zone transfer to         %s\n", who); werr != nil {
			return werr
		}
		told := p.Paint(output.ColorYellow, "nobody")
		if len(got.NotifyTargets) > 0 {
			told = strings.Join(got.NotifyTargets, ", ")
		}
		if _, werr := fmt.Fprintf(w, "a change is announced to %s\n", told); werr != nil {
			return werr
		}
		named := p.Paint(output.ColorYellow, "nobody")
		if len(got.Resolvers) > 0 {
			named = strings.Join(got.Resolvers, ", ")
		}
		if _, werr := fmt.Fprintf(w, "trusted resolvers        %s\n", named); werr != nil {
			return werr
		}
		passed := p.Paint(output.ColorYellow, "nobody")
		if len(got.Proxies) > 0 {
			passed = strings.Join(got.Proxies, ", ")
		}
		_, werr := fmt.Fprintf(w, "trusted proxies          %s\n", passed)
		return werr
	})
}
