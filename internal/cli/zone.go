package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/suggest"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// newZoneCommand groups everything that acts on a whole zone.
func newZoneCommand(opts *options) *cobra.Command {
	f := clientFlags{opts: opts}

	cmd := &cobra.Command{
		Use:     "zone",
		Aliases: []string{"z"},
		Short:   "Work with whole zones",
		Long: "Work with whole zones: create, import and export them, check them, and\n" +
			"restore one to an earlier serial.\n\n" +
			"A zone given as a network, such as 192.168.0.0/16, is the reverse zone\n" +
			"that answers for it.",
		Args: usageArgs(cobra.NoArgs),
		Example: "  weg zone list\n" +
			"  weg zone create example.com\n" +
			"  weg zone import db.example.com\n" +
			"  weg zone check example.com",
		RunE: func(c *cobra.Command, _ []string) error { return c.Help() },
	}
	f.register(cmd)

	cmd.AddCommand(newZoneListCommand(opts, &f))
	cmd.AddCommand(newZoneShowCommand(opts, &f))
	cmd.AddCommand(newZoneCreateCommand(opts, &f))
	cmd.AddCommand(newZoneUpdateCommand(opts, &f))
	cmd.AddCommand(newZoneEnableCommand(opts, &f))
	cmd.AddCommand(newZoneDisableCommand(opts, &f))
	cmd.AddCommand(newZoneDeleteCommand(opts, &f))
	cmd.AddCommand(newZoneRollbackCommand(opts, &f))
	cmd.AddCommand(newZoneImportCommand(opts, &f))
	cmd.AddCommand(newZoneExportCommand(opts, &f))
	cmd.AddCommand(newZoneCheckCommand(opts, &f))
	cmd.AddCommand(newZoneReconcileCommand(opts, &f))
	return cmd
}

// zoneImported is what an import reports.
type zoneImported struct {
	Zone         string           `json:"zone"`
	Records      int              `json:"records"`
	Serial       int64            `json:"serial"`
	Skipped      []skippedRecord  `json:"skipped,omitempty"`
	Conflicts    []recordConflict `json:"conflicts,omitempty"`
	MissingZones []missingZoneRef `json:"missingZones,omitempty"`
}

type skippedRecord struct {
	Record string `json:"record"`
	Reason string `json:"reason"`
}

type missingZoneRef struct {
	Address  string `json:"address"`
	ZoneName string `json:"zoneName"`
}

func newZoneImportCommand(opts *options, f *clientFlags) *cobra.Command {
	var origin string

	cmd := &cobra.Command{
		Use:   "import [FILE]",
		Short: "Bring a zone in from a zonefile",
		Long: "Read a zonefile and create the zone it describes.\n\n" +
			"The zone is whichever name the file's SOA sits at, and the serial in\n" +
			"the file is the serial the zone starts at, so secondaries that have\n" +
			"already seen it keep working. With no FILE, or with -, the file is\n" +
			"read from standard input.",
		Args: usageArgs(cobra.MaximumNArgs(1)),
		Example: "  weg zone import db.example.com\n" +
			"  named-checkzone -D example.com db.example.com | weg zone import\n" +
			"  weg zone import --origin example.com. db.example.com --output json",

		RunE: func(c *cobra.Command, args []string) error {
			return runZoneImport(c.Context(), opts, f, args, origin)
		},
	}
	cmd.Flags().StringVar(&origin, "origin", "",
		"where relative names resolve from, for a file with no $ORIGIN")
	return cmd
}

func runZoneImport(
	ctx context.Context, opts *options, f *clientFlags, args []string, origin string,
) (err error) {
	client, err := f.client()
	if err != nil {
		return err
	}

	body, closeBody, err := openInput(args, opts)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeBody()) }()

	var params gen.ImportZoneParams
	if origin != "" {
		params.Origin = &origin
	}

	resp, err := client.ImportZoneWithBodyWithResponse(ctx, &params, "text/dns", body)
	if err != nil {
		return err
	}
	if resp.JSON201 == nil {
		return apiError(resp.HTTPResponse.StatusCode, resp.Body)
	}
	out := resp.JSON201

	report := zoneImported{
		Zone:    out.Zone.Name,
		Records: out.Records,
	}
	if out.Zone.Soa.Serial != nil {
		report.Serial = *out.Zone.Soa.Serial
	}
	for _, s := range deref(out.Skipped, nil) {
		report.Skipped = append(report.Skipped, skippedRecord{Record: s.Record, Reason: s.Reason})
	}
	report.Conflicts = listConflicts(out.Conflicts)
	for _, m := range deref(out.MissingZones, nil) {
		report.MissingZones = append(report.MissingZones, missingZoneRef{
			Address: m.Address, ZoneName: m.ZoneName,
		})
	}

	return opts.Printer().Print(report, func(w io.Writer) error {
		if _, werr := fmt.Fprintf(w, "imported %s: %d records, serial %d\n",
			report.Zone, report.Records, report.Serial); werr != nil {
			return werr
		}
		// What a person has to decide about, spelled out rather than
		// left in a JSON field nobody looked at.
		for _, s := range report.Skipped {
			if _, werr := fmt.Fprintf(w, "  skipped %s\n    %s\n", s.Record, s.Reason); werr != nil {
				return werr
			}
		}
		if werr := printConflicts(w, report.Conflicts); werr != nil {
			return werr
		}
		for _, m := range report.MissingZones {
			if _, werr := fmt.Fprintf(w,
				"  no reverse zone covers %s; create %s to have PTRs generated for it\n",
				m.Address, m.ZoneName); werr != nil {
				return werr
			}
		}
		return nil
	})
}

// zoneExported is what an export reports when it is asked for something other
// than the file itself.
type zoneExported struct {
	Zone    string `json:"zone"`
	Content string `json:"content"`
}

func newZoneExportCommand(opts *options, f *clientFlags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "export ZONE",
		Short: "Write a zone out as a zonefile",
		Long: "Write a zone in the presentation format of RFC 1035 §5, which any\n" +
			"other authoritative server reads.\n\n" +
			"With --output text the file goes to standard output unchanged, so it\n" +
			"can be redirected into a file or piped into another tool. The other\n" +
			"formats wrap it, for a caller that wants the zone name with it.",
		Args: usageArgs(cobra.ExactArgs(1)),
		Example: "  weg zone export example.com > db.example.com\n" +
			"  weg zone export example.com | named-checkzone example.com /dev/stdin",

		RunE: func(c *cobra.Command, args []string) error {
			return runZoneExport(c.Context(), opts, f, args[0])
		},
		ValidArgsFunction: completeZones(f),
	}
	return cmd
}

func runZoneExport(ctx context.Context, opts *options, f *clientFlags, name string) error {
	client, err := f.client()
	if err != nil {
		return err
	}

	z, err := findZone(ctx, client, name)
	if err != nil {
		return err
	}

	resp, err := client.ExportZoneWithResponse(ctx, z.Id)
	if err != nil {
		return err
	}
	if resp.HTTPResponse.StatusCode != http.StatusOK {
		return apiError(resp.HTTPResponse.StatusCode, resp.Body)
	}

	return opts.Printer().Print(
		zoneExported{Zone: z.Name, Content: string(resp.Body)},
		func(io.Writer) error {
			// The file itself, unchanged: this is the one command whose output
			// is meant to be read by another server rather than by a person.
			_, werr := opts.Printer().Out().Write(resp.Body)
			return werr
		})
}

// findZone turns a name a person typed into the zone it belongs to.
func findZone(
	ctx context.Context, client *gen.ClientWithResponses, name string,
) (*gen.Zone, error) {
	qualified, err := zoneArgument(name)
	if err != nil {
		return nil, err
	}

	resp, lerr := client.ListZonesWithResponse(ctx, &gen.ListZonesParams{Name: &qualified})
	err = lerr
	if err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, apiError(resp.HTTPResponse.StatusCode, resp.Body)
	}
	if len(resp.JSON200.Items) == 0 {
		// One more request, for the name a typed one most likely meant.
		var names []string
		if held, herr := allZones(ctx, client, gen.ListZonesParams{}, 0); herr == nil {
			for i := range held {
				names = append(names, held[i].Name)
			}
		}
		return nil, fmt.Errorf("no zone named %q on this server%s", qualified,
			suggest.DidYouMean(qualified, names))
	}
	return &resp.JSON200.Items[0], nil
}

// openInput returns the file to read, and a function that closes it.
//
// Standard input is not closed: it is not ours to close, and a caller that
// piped into us may have more to do with it.
func openInput(args []string, opts *options) (io.Reader, func() error, error) {
	if len(args) == 0 || args[0] == "-" {
		if opts.stdin != nil {
			return opts.stdin, func() error { return nil }, nil
		}
		return os.Stdin, func() error { return nil }, nil
	}

	file, err := os.Open(args[0])
	if err != nil {
		return nil, nil, fmt.Errorf("read the zonefile: %w", err)
	}
	// Handed over as a plain reader rather than as the file. A request closes
	// a body it can close, so passing the file would have it closed twice —
	// once by the transport and once here, and the second close is an error
	// that would surface as the command's failure. Ownership stays here, which
	// is also the only place that can close it when the request is never made.
	return readerOnly{file}, file.Close, nil
}

// readerOnly hides a reader's Close method from whoever it is handed to.
type readerOnly struct{ io.Reader }

// deref reads an optional slice, falling back to nil.
func deref[T any](p *[]T, fallback []T) []T {
	if p == nil {
		return fallback
	}
	return *p
}

// zoneArgument turns what a person typed into the apex to look for.
//
// A network is accepted wherever a zone name is, because `weg zone create`
// takes one and a person who created a zone that way has no reason to work out
// what it ended up called.
func zoneArgument(name string) (string, error) {
	if p, err := netip.ParsePrefix(name); err == nil {
		apex, nerr := zone.ReverseZoneName(p)
		if nerr != nil {
			return "", nerr
		}
		return apex.String(), nil
	}

	// A bare address is the near miss worth catching. It parses as a name,
	// since all-numeric labels are legal, so without this it would be looked up
	// as a forward zone and reported missing, which says nothing useful.
	if addr, err := netip.ParseAddr(name); err == nil {
		network := netip.PrefixFrom(addr, 24)
		if addr.Is6() {
			network = netip.PrefixFrom(addr, 64)
		}
		return "", fmt.Errorf(
			"%q is an address, not a zone: say %s for the reverse zone that answers for it",
			name, network.Masked())
	}

	// A trailing dot is optional here for the same reason it is optional
	// everywhere else a person types a zone name.
	if !strings.HasSuffix(name, ".") {
		name += "."
	}
	return name, nil
}
