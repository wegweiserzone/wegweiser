package api

import (
	"context"
	"net/netip"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/apply"
	"github.com/wegweiserzone/wegweiser/internal/store"
)

// settings is what a client is told, and what the server holds after a change.
type settings struct {
	policy    apply.Policy
	allow     apply.TransferAllow
	notify    []apply.NotifyTarget
	resolvers []netip.Prefix
	proxies   []netip.Prefix
}

// GetSettings reports the defaults a zone that says nothing inherits.
func (s *Server) GetSettings(
	ctx context.Context, _ gen.GetSettingsRequestObject,
) (gen.GetSettingsResponseObject, error) {
	var cur settings
	if err := s.store.View(ctx, func(r store.Reader) error {
		var verr error
		cur, verr = s.settings(ctx, r)
		return verr
	}); err != nil {
		return nil, err
	}
	return gen.GetSettings200JSONResponse(settingsToAPI(cur)), nil
}

// UpdateSettings changes them. A field the request leaves out is left alone,
// so a client may send only what it means to change. Two lists take more than
// the rest. A named proxy can claim to be any client, and so gets past the limit
// on failed sign-ins (D68). Whoever may transfer goes on taking every zone after
// the token that let them is revoked (D26).
func (s *Server) UpdateSettings(
	ctx context.Context, req gen.UpdateSettingsRequestObject,
) (gen.UpdateSettingsResponseObject, error) {
	if req.Body != nil && req.Body.Proxies != nil {
		if err := requireAdmin(ctx, "changing the trusted proxies"); err != nil {
			return nil, err
		}
	}
	if req.Body != nil && req.Body.TransferAllow != nil {
		if err := requireAdmin(ctx, "changing who may transfer a zone"); err != nil {
			return nil, err
		}
	}
	changes, err := settingChanges(req.Body)
	if err != nil {
		return nil, err
	}
	// Through the applier, not into the store: a setting is read while a
	// change is planned, so it is replicated state and travels in a batch like
	// everything else this path writes (D32).
	if len(changes) > 0 {
		if serr := s.applier.SetSettings(ctx, changes); serr != nil {
			return nil, serr
		}
		ctx = context.WithoutCancel(ctx) // it is written, whatever is left of the request's time
	}

	// Read back rather than echo what was sent: the response then says what
	// the server holds, including the parts this request did not touch.
	var cur settings
	if verr := s.store.View(ctx, func(r store.Reader) error {
		var rerr error
		cur, rerr = s.settings(ctx, r)
		return rerr
	}); verr != nil {
		return nil, verr
	}

	return gen.UpdateSettings200JSONResponse(settingsToAPI(cur)), nil
}

// settings reads everything a client asking about them is told.
func (s *Server) settings(ctx context.Context, r store.Reader) (settings, error) {
	pol, err := s.applier.Policy(ctx, r)
	if err != nil {
		return settings{}, err
	}
	allow, err := apply.StoredTransferAllow(ctx, r)
	if err != nil {
		return settings{}, err
	}
	notify, err := apply.StoredNotifyTargets(ctx, r)
	if err != nil {
		return settings{}, err
	}
	resolvers, err := apply.StoredResolvers(ctx, r)
	if err != nil {
		return settings{}, err
	}
	proxies, err := apply.StoredProxies(ctx, r)
	if err != nil {
		return settings{}, err
	}
	return settings{policy: pol, allow: allow, notify: notify, resolvers: resolvers, proxies: proxies}, nil
}

// settingsToAPI renders the settings in force.
func settingsToAPI(cur settings) gen.Settings {
	return gen.Settings{
		ReverseConflictPolicy: gen.ReverseConflictPolicy(cur.policy),
		// An empty list is nobody rather than absent, so a client can tell "no
		// transfers" from "this server did not say".
		TransferAllow: apply.TransferAllowText(cur.allow),
		NotifyTargets: apply.NotifyTargetsText(cur.notify),
		Resolvers:     apply.AddressesText(cur.resolvers),
		Proxies:       apply.AddressesText(cur.proxies),
	}
}

// settingChanges turns what a request asked for into the changes that carry it
// out. A field the request leaves out produces none, so it is left alone.
func settingChanges(body *gen.UpdateSettings) ([]apply.SettingChange, error) {
	if body == nil {
		return nil, nil
	}

	var out []apply.SettingChange
	if body.ReverseConflictPolicy != nil {
		c, err := apply.PolicyChange(apply.Policy(*body.ReverseConflictPolicy))
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if body.NotifyTargets != nil {
		targets, err := apply.ParseNotifyTargets(*body.NotifyTargets)
		if err != nil {
			return nil, err
		}
		c, cerr := apply.NotifyTargetsChange(targets)
		if cerr != nil {
			return nil, cerr
		}
		out = append(out, c)
	}
	if body.TransferAllow != nil {
		allow, err := apply.ParseTransferAllow(*body.TransferAllow)
		if err != nil {
			return nil, err
		}
		c, cerr := apply.TransferAllowChange(allow)
		if cerr != nil {
			return nil, cerr
		}
		out = append(out, c)
	}
	if body.Resolvers != nil {
		resolvers, err := apply.ParseAddresses(*body.Resolvers)
		if err != nil {
			return nil, err
		}
		c, cerr := apply.ResolversChange(resolvers)
		if cerr != nil {
			return nil, cerr
		}
		out = append(out, c)
	}
	if body.Proxies != nil {
		proxies, err := apply.ParseAddresses(*body.Proxies)
		if err != nil {
			return nil, err
		}
		c, cerr := apply.ProxiesChange(proxies)
		if cerr != nil {
			return nil, cerr
		}
		out = append(out, c)
	}
	return out, nil
}
