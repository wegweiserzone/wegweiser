package api

import (
	"context"
	"net/http"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/certs"
)

// Every route here describes the member asked and is answered where it lands,
// never forwarded: each member answers under a certificate of its own (D55).

// GetCertificate says which certificate this member answers under.
func (s *Server) GetCertificate(
	ctx context.Context, _ gen.GetCertificateRequestObject,
) (gen.GetCertificateResponseObject, error) {
	if err := s.certificateAccess(ctx, "reading the certificate"); err != nil {
		return nil, err
	}
	return gen.GetCertificate200JSONResponse(s.certificateState(s.certs.Current())), nil
}

// UploadCertificate serves an uploaded chain and key from the next connection on.
func (s *Server) UploadCertificate(
	ctx context.Context, req gen.UploadCertificateRequestObject,
) (gen.UploadCertificateResponseObject, error) {
	if err := s.certificateAccess(ctx, "replacing the certificate"); err != nil {
		return nil, err
	}
	info, err := s.certs.Upload(ctx, []byte(req.Body.Chain), []byte(req.Body.Key))
	if err != nil {
		return nil, err
	}
	return gen.UploadCertificate200JSONResponse(s.certificateState(info)), nil
}

// ResetCertificate goes back to the member's own self-signed certificate.
func (s *Server) ResetCertificate(
	ctx context.Context, _ gen.ResetCertificateRequestObject,
) (gen.ResetCertificateResponseObject, error) {
	if err := s.certificateAccess(ctx, "resetting the certificate"); err != nil {
		return nil, err
	}
	info, err := s.certs.Reset(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ResetCertificate200JSONResponse(s.certificateState(info)), nil
}

// RequestCertificate makes a key that stays here and a signing request for it.
func (s *Server) RequestCertificate(
	ctx context.Context, req gen.RequestCertificateRequestObject,
) (gen.RequestCertificateResponseObject, error) {
	if err := s.certificateAccess(ctx, "requesting a certificate"); err != nil {
		return nil, err
	}
	csr, err := s.certs.Request(ctx, req.Body.Names)
	if err != nil {
		return nil, err
	}
	return gen.RequestCertificate201JSONResponse{Csr: string(csr)}, nil
}

// CompleteCertificateRequest serves the chain signed for the waiting request.
func (s *Server) CompleteCertificateRequest(
	ctx context.Context, req gen.CompleteCertificateRequestRequestObject,
) (gen.CompleteCertificateRequestResponseObject, error) {
	if err := s.certificateAccess(ctx, "completing a certificate request"); err != nil {
		return nil, err
	}
	info, err := s.certs.Complete(ctx, []byte(req.Body.Chain))
	if err != nil {
		return nil, err
	}
	return gen.CompleteCertificateRequest200JSONResponse(s.certificateState(info)), nil
}

// DropCertificateRequest forgets the waiting request and its key.
func (s *Server) DropCertificateRequest(
	ctx context.Context, _ gen.DropCertificateRequestRequestObject,
) (gen.DropCertificateRequestResponseObject, error) {
	if err := s.certificateAccess(ctx, "dropping a certificate request"); err != nil {
		return nil, err
	}
	if err := s.certs.DropRequest(ctx); err != nil {
		return nil, err
	}
	return gen.DropCertificateRequest204Response{}, nil
}

// certificateAccess refuses a caller without the admin scope, and every caller
// of a server that holds no certificate manager.
func (s *Server) certificateAccess(ctx context.Context, attempted string) error {
	if err := requireAdmin(ctx, attempted); err != nil {
		return err
	}
	if s.certs == nil {
		return &apiError{
			status: http.StatusNotFound,
			kind:   typeNotFound,
			title:  "Not found",
			detail: "this server manages no certificate of its own",
		}
	}
	return nil
}

// certificateState renders what is served, with the waiting request and the
// member answering. It has no key to render.
func (s *Server) certificateState(info certs.Info) gen.CertificateState {
	out := gen.CertificateState{
		Source:      gen.CertificateStateSource(info.Source),
		Names:       info.Names,
		Issuer:      info.Issuer,
		NotBefore:   info.NotBefore,
		NotAfter:    info.NotAfter,
		Fingerprint: info.Fingerprint,
	}
	if out.Names == nil {
		out.Names = []string{}
	}
	if s.cluster != nil {
		id, _ := s.cluster.Member()
		out.Member = &id
	}
	if names, csr, since, ok := s.certs.Pending(); ok {
		out.Pending = &gen.CertificatePending{Names: names, Csr: string(csr), Since: since}
	}
	// The EAB key is not part of what ACMEStatus hands out.
	if cfg, last, lastErr, next, ok := s.certs.ACMEStatus(); ok {
		a := &gen.CertificateACMEState{Directory: cfg.Directory, Names: cfg.Names, Eab: cfg.EABKeyID != ""}
		if cfg.Email != "" {
			a.Email = &cfg.Email
		}
		if !last.IsZero() {
			a.LastAttempt = &last
		}
		if lastErr != "" {
			a.LastError = &lastErr
		}
		if !next.IsZero() {
			a.NextRenewal = &next
		}
		out.Acme = a
	}
	return out
}
