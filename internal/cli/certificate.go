package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
)

// newCertificateCommand groups what replaces the certificate a server
// answers under (D55).
func newCertificateCommand(opts *options) *cobra.Command {
	f := clientFlags{opts: opts}

	cmd := &cobra.Command{
		Use:     "certificate",
		Aliases: []string{"cert"},
		Short:   "Show and replace the certificate a server answers under",
		Long: "Every server answers over HTTPS under a certificate of its own, one it\n" +
			"makes for itself on its first start. It is replaced with an uploaded\n" +
			"one, or with one a CA signs from a request the server writes, so that\n" +
			"the key never leaves it, or the server orders it through ACME itself.\n" +
			"`weg certificate reset` goes back to the server's own.\n\n" +
			"A certificate belongs to the member asked. In a cluster each member is\n" +
			"asked for its own with --server. All of it needs the admin scope, and\n" +
			"a private key is never read back.",
		Args: usageArgs(cobra.NoArgs),
		Example: "  weg certificate show\n" +
			"  weg certificate upload --chain fullchain.pem --key privkey.pem\n" +
			"  weg certificate request ns1.example.com --out ns1.csr\n" +
			"  weg certificate complete --chain ns1.pem\n" +
			"  weg certificate acme ns1.example.com --directory letsencrypt",
		RunE: func(c *cobra.Command, _ []string) error { return c.Help() },
	}
	f.register(cmd)

	cmd.AddCommand(newCertificateShowCommand(opts, &f))
	cmd.AddCommand(newCertificateUploadCommand(opts, &f))
	cmd.AddCommand(newCertificateRequestCommand(opts, &f))
	cmd.AddCommand(newCertificateCompleteCommand(opts, &f))
	cmd.AddCommand(newCertificateCancelCommand(opts, &f))
	cmd.AddCommand(newCertificateACMECommand(opts, &f))
	cmd.AddCommand(newCertificateResetCommand(opts, &f))
	return cmd
}

func newCertificateShowCommand(opts *options, f *clientFlags) *cobra.Command {
	return &cobra.Command{
		Use:     "show",
		Aliases: []string{"get"},
		Short:   "Print the certificate the server answers under",
		Long: "Print where the certificate came from, the names it is valid for, who\n" +
			"issued it, how long it is valid and the fingerprint of its key, which is\n" +
			"what weg pins. A request waiting for its certificate is listed too.",
		Args:    usageArgs(cobra.NoArgs),
		Example: "  weg certificate show\n  weg certificate show --output json",
		RunE: func(c *cobra.Command, _ []string) error {
			client, err := f.client()
			if err != nil {
				return err
			}
			resp, err := client.GetCertificateWithResponse(c.Context())
			if err != nil {
				return err
			}
			if resp.JSON200 == nil {
				return apiError(resp.HTTPResponse.StatusCode, resp.Body)
			}
			return printCertificate(opts, resp.JSON200)
		},
	}
}

func newCertificateUploadCommand(opts *options, f *clientFlags) *cobra.Command {
	var chainFile, keyFile string
	cmd := &cobra.Command{
		Use:   "upload --chain FILE --key FILE",
		Short: "Answer under a certificate and key of your own",
		Long: "Answer under the certificate in the chain file, its intermediates after\n" +
			"it, with the private key in the key file. Both are PEM. The key may be\n" +
			"ECDSA P-256 or P-384, or RSA of at least 2048 bits.\n\n" +
			"It is served from the next connection on, without a restart. A chain\n" +
			"that has expired or belongs to another key is refused.",
		Args:    usageArgs(cobra.NoArgs),
		Example: "  weg certificate upload --chain fullchain.pem --key privkey.pem",
		RunE: func(c *cobra.Command, _ []string) error {
			chain, err := readFlagFile("--chain", chainFile)
			if err != nil {
				return err
			}
			key, err := readFlagFile("--key", keyFile)
			if err != nil {
				return err
			}
			client, err := f.client()
			if err != nil {
				return err
			}
			resp, err := client.UploadCertificateWithResponse(c.Context(),
				gen.CertificateUpload{Chain: chain, Key: key})
			if err != nil {
				return err
			}
			if resp.JSON200 == nil {
				return apiError(resp.HTTPResponse.StatusCode, resp.Body)
			}
			return printCertificate(opts, resp.JSON200)
		},
	}
	cmd.Flags().StringVar(&chainFile, "chain", "", "the PEM file holding the certificate and its intermediates")
	cmd.Flags().StringVar(&keyFile, "key", "", "the PEM file holding the private key")
	mustRequire(cmd, "chain")
	mustRequire(cmd, "key")
	return cmd
}

func newCertificateRequestCommand(opts *options, f *clientFlags) *cobra.Command {
	var out string
	cmd := &cobra.Command{
		Use:   "request NAME...",
		Short: "Have the server write a signing request for a CA",
		Long: "The server makes a key, which stays on it, and a certificate signing\n" +
			"request for the names given, the first of them the common name. A name\n" +
			"is a DNS name, a wildcard allowed as its whole first label, or an IP\n" +
			"address. The request goes to standard output, or to the file --out\n" +
			"names.\n\n" +
			"Nothing served changes until the chain a CA signs for it comes back\n" +
			"through `weg certificate complete`. One request waits at a time, and a\n" +
			"new one replaces it. `weg certificate cancel` forgets it.",
		Args: usageArgs(cobra.MinimumNArgs(1)),
		Example: "  weg certificate request ns1.example.com > ns1.csr\n" +
			"  weg certificate request ns1.example.com 192.0.2.1 --out ns1.csr",
		RunE: func(c *cobra.Command, args []string) error {
			return runCertificateRequest(c.Context(), opts, f, args, out)
		},
	}
	cmd.Flags().StringVar(&out, "out", "", "write the request to this file rather than to standard output")
	return cmd
}

func runCertificateRequest(ctx context.Context, opts *options, f *clientFlags, names []string, out string) error {
	client, err := f.client()
	if err != nil {
		return err
	}
	resp, err := client.RequestCertificateWithResponse(ctx, gen.CertificateRequest{Names: names})
	if err != nil {
		return err
	}
	if resp.JSON201 == nil {
		return apiError(resp.HTTPResponse.StatusCode, resp.Body)
	}
	made := resp.JSON201

	if out == "" {
		return opts.Printer().Print(made, func(w io.Writer) error {
			_, werr := io.WriteString(w, made.Csr)
			return werr
		})
	}
	if werr := os.WriteFile(out, []byte(made.Csr), 0o600); werr != nil {
		return fmt.Errorf("write the signing request: %w", werr)
	}
	return opts.Printer().Print(made, func(w io.Writer) error {
		_, werr := fmt.Fprintf(w, "wrote a signing request for %s to %s\n", strings.Join(names, ", "), out)
		return werr
	})
}

func newCertificateCompleteCommand(opts *options, f *clientFlags) *cobra.Command {
	var chainFile string
	cmd := &cobra.Command{
		Use:   "complete --chain FILE",
		Short: "Answer under the certificate a CA signed for the waiting request",
		Long: "Answer under the chain a CA signed for the waiting request, with the\n" +
			"key the server made for it. The chain is PEM, the certificate first and\n" +
			"its intermediates after it. A chain for another key is refused.",
		Args:    usageArgs(cobra.NoArgs),
		Example: "  weg certificate complete --chain ns1.pem",
		RunE: func(c *cobra.Command, _ []string) error {
			chain, err := readFlagFile("--chain", chainFile)
			if err != nil {
				return err
			}
			client, err := f.client()
			if err != nil {
				return err
			}
			resp, err := client.CompleteCertificateRequestWithResponse(c.Context(), gen.CertificateChain{Chain: chain})
			if err != nil {
				return err
			}
			if resp.JSON200 == nil {
				return apiError(resp.HTTPResponse.StatusCode, resp.Body)
			}
			return printCertificate(opts, resp.JSON200)
		},
	}
	cmd.Flags().StringVar(&chainFile, "chain", "", "the PEM file holding the signed certificate and its intermediates")
	mustRequire(cmd, "chain")
	return cmd
}

func newCertificateACMECommand(opts *options, f *clientFlags) *cobra.Command {
	var directory, email, keyID, keyFile string
	cmd := &cobra.Command{
		Use:   "acme NAME... --directory letsencrypt|letsencrypt-staging|URL",
		Short: "Have the server order its certificate through ACME",
		Long: "The server orders a certificate for the names given from the ACME\n" +
			"directory, at once and again once a third of its lifetime is left. The\n" +
			"directory is letsencrypt, letsencrypt-staging, or the https URL of any\n" +
			"other. A CA that wants an external account binding hands out a key id\n" +
			"and an HMAC key: the id goes to --eab-key-id, the key into a file that\n" +
			"--eab-key-file names.\n\n" +
			"The challenge is DNS-01, answered with a record the server writes into\n" +
			"its own zone and takes away again, so every name has to lie in a zone\n" +
			"the server holds, and the CA has to be able to ask it. The order runs\n" +
			"after this returns; `weg certificate show` says how it went.",
		Args: usageArgs(cobra.MinimumNArgs(1)),
		Example: "  weg certificate acme ns1.example.com --directory letsencrypt --email hostmaster@example.com\n" +
			"  weg certificate acme '*.example.com' --directory https://acme.example.net/directory \\\n" +
			"      --eab-key-id kid-1 --eab-key-file eab.key",
		RunE: func(c *cobra.Command, args []string) error {
			if (keyID == "") != (keyFile == "") {
				return usageError{errors.New("--eab-key-id and --eab-key-file go together, both or neither")}
			}
			body := gen.CertificateACME{Directory: directory, Names: args}
			if email != "" {
				body.Email = &email
			}
			if keyID != "" {
				key, err := readFlagFile("--eab-key-file", keyFile)
				if err != nil {
					return err
				}
				key = strings.TrimSpace(key)
				body.EabKeyId, body.EabKey = &keyID, &key
			}
			client, err := f.client()
			if err != nil {
				return err
			}
			resp, err := client.UseACMEWithResponse(c.Context(), body)
			if err != nil {
				return err
			}
			if resp.JSON202 == nil {
				return apiError(resp.HTTPResponse.StatusCode, resp.Body)
			}
			return printCertificate(opts, resp.JSON202)
		},
	}
	cmd.Flags().StringVar(&directory, "directory", "", "the ACME directory: letsencrypt, letsencrypt-staging or a URL")
	cmd.Flags().StringVar(&email, "email", "", "the account's contact address")
	cmd.Flags().StringVar(&keyID, "eab-key-id", "", "the key id of an external account binding")
	cmd.Flags().StringVar(&keyFile, "eab-key-file", "", "the file holding the HMAC key of an external account binding")
	mustRequire(cmd, "directory")
	return cmd
}

// certificateCancelled is what cancelling a request reports.
type certificateCancelled struct {
	Cancelled bool `json:"cancelled"`
}

func newCertificateCancelCommand(opts *options, f *clientFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "cancel",
		Short: "Forget the waiting request and its key",
		Long: "Forget the request waiting for its certificate, and the key the server\n" +
			"made for it. A chain a CA signs for it afterwards is refused. Nothing\n" +
			"served changes, and cancelling when no request waits is not an error.",
		Args:    usageArgs(cobra.NoArgs),
		Example: "  weg certificate cancel",
		RunE: func(c *cobra.Command, _ []string) error {
			client, err := f.client()
			if err != nil {
				return err
			}
			resp, err := client.DropCertificateRequestWithResponse(c.Context())
			if err != nil {
				return err
			}
			if resp.StatusCode() != http.StatusNoContent {
				return apiError(resp.StatusCode(), resp.Body)
			}
			return opts.Printer().Print(certificateCancelled{Cancelled: true}, func(w io.Writer) error {
				_, werr := fmt.Fprintln(w, "the waiting request is cancelled, and its key is gone")
				return werr
			})
		},
	}
}

func newCertificateResetCommand(opts *options, f *clientFlags) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "reset",
		Short: "Go back to the server's own certificate",
		Long: "Answer under the self-signed certificate the server made on its first\n" +
			"start again, the same one as before, so a fingerprint pinned on it\n" +
			"holds. The certificate replaced is gone, and a client that trusted it\n" +
			"through a CA no longer will. A request waiting for its certificate\n" +
			"keeps waiting.",
		Args:    usageArgs(cobra.NoArgs),
		Example: "  weg certificate reset\n  weg certificate reset --yes",
		RunE: func(c *cobra.Command, _ []string) error {
			if !yes {
				if cerr := confirm(opts, "forget this certificate and answer under the server's own"); cerr != nil {
					return cerr
				}
			}
			client, err := f.client()
			if err != nil {
				return err
			}
			resp, err := client.ResetCertificateWithResponse(c.Context())
			if err != nil {
				return err
			}
			if resp.JSON200 == nil {
				return apiError(resp.HTTPResponse.StatusCode, resp.Body)
			}
			return printCertificate(opts, resp.JSON200)
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "reset without asking")
	return cmd
}

// readFlagFile reads the file a flag names. Key material is only ever read
// from a file, so it does not end up in a shell's history or a process list.
func readFlagFile(flag, path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", usageError{fmt.Errorf("%s: %w", flag, err)}
	}
	return string(raw), nil
}

// printCertificate prints a certificate's state, one fact to a line.
func printCertificate(opts *options, st *gen.CertificateState) error {
	return opts.Printer().Print(st, func(w io.Writer) error {
		lines := [][2]string{
			{"source", certificateSource(st.Source)},
			{"names", strings.Join(st.Names, ", ")},
			{"issuer", st.Issuer},
			{"valid", st.NotBefore.Local().Format(time.DateOnly) + " to " + st.NotAfter.Local().Format(time.DateOnly)},
			{"fingerprint", st.Fingerprint},
		}
		if st.Member != nil {
			lines = append(lines, [2]string{"member", *st.Member})
		}
		if p := st.Pending; p != nil {
			lines = append(lines, [2]string{"waiting", fmt.Sprintf(
				"a request for %s, since %s; `weg certificate complete` takes its chain, `weg certificate cancel` forgets it",
				strings.Join(p.Names, ", "), p.Since.Local().Format(time.DateOnly))})
		}
		if a := st.Acme; a != nil {
			lines = append(lines, [2]string{"acme", strings.Join(a.Names, ", ") + " from " + a.Directory})
			if a.LastAttempt != nil {
				last := a.LastAttempt.Local().Format(time.DateTime) + ", succeeded"
				if a.LastError != nil {
					last = a.LastAttempt.Local().Format(time.DateTime) + ", failed: " + *a.LastError
				}
				lines = append(lines, [2]string{"last order", last})
			}
			if a.NextRenewal != nil {
				lines = append(lines, [2]string{"next renewal", a.NextRenewal.Local().Format(time.DateTime)})
			}
		}
		for _, line := range lines {
			if _, err := fmt.Fprintf(w, "%-12s %s\n", line[0], line[1]); err != nil {
				return err
			}
		}
		return nil
	})
}

// certificateSource is where a certificate came from, as a reader says it.
func certificateSource(s gen.CertificateStateSource) string {
	switch s {
	case gen.CertificateStateSourceSelfSigned:
		return "self-signed, made by the server itself"
	case gen.CertificateStateSourceUpload:
		return "uploaded"
	case gen.CertificateStateSourceRequest:
		return "signed from a request the server wrote"
	case gen.CertificateStateSourceAcme:
		return "ACME"
	default:
		return string(s)
	}
}
