package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// The cookie and the header a session travels in. They are repeated from
// internal/api rather than imported, as basePath is: a client should not need
// the server to know where to knock.
const (
	sessionCookie = "weg_session"
	csrfCookie    = "weg_csrf"
	csrfHeader    = "X-Wegweiser-CSRF"
)

// sessionsFile is where weg login keeps its sessions, below the directory
// weg keeps its files in.
const sessionsFile = "sessions.json"

// heldSession is what weg login kept for a server: a session it opened, or an
// API token it was given (D69).
type heldSession struct {
	// Value is the sealed session, sent back as the cookie, and CSRF the
	// value a write repeats in the header. Both are the server's and are
	// carried, never read.
	Value string `json:"session,omitempty"`
	CSRF  string `json:"csrf,omitempty"`

	// Token is an API token, in place of the session. It is good until it is
	// revoked, so nothing here says when it ends.
	Token string `json:"token,omitempty"`

	// Name is who signed in, for weg logout to say whom it signed out.
	Name    string    `json:"name"`
	Expires time.Time `json:"expires,omitzero"`
}

// ended reports whether a session has run out. A token does not.
func (h *heldSession) ended(now time.Time) bool { return h.Token == "" && !now.Before(h.Expires) }

// attach puts the session on a request, as a browser would send it, or the
// token, as a program would.
func (h *heldSession) attach(r *http.Request) {
	if h.Token != "" {
		r.Header.Set("Authorization", "Bearer "+h.Token)
		return
	}
	//nolint:gosec // G124: a cookie sent back, not set; its attributes were the server's to give
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: h.Value})
	r.Header.Set(csrfHeader, h.CSRF)
}

// heldSessions is the file: one session or token per server address, and the
// address signed in at last, which is the one asked when nothing names another.
type heldSessions struct {
	Current string                 `json:"current,omitempty"`
	Servers map[string]heldSession `json:"servers"`
}

// currentServer is the address weg login was last used with, and empty when
// there is none. A file that cannot be read counts as none: whoever needs what
// is in it reads it next, and reports what is wrong.
func (o *options) currentServer() string {
	held, _, err := o.readSessions()
	if err != nil {
		return ""
	}
	return held.Current
}

// sessionsPath is the file the sessions are kept in.
func (o *options) sessionsPath() (string, error) {
	dir := ""
	if o != nil {
		dir = o.configDir
	}
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return "", fmt.Errorf("no directory to keep a session in: %w", err)
		}
		dir = filepath.Join(base, "wegweiser")
	}
	return filepath.Join(dir, sessionsFile), nil
}

// readSessions reads the file, which is empty when there is none.
func (o *options) readSessions() (heldSessions, string, error) {
	held := heldSessions{Servers: map[string]heldSession{}}
	path, err := o.sessionsPath()
	if err != nil {
		return held, "", err
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return held, path, nil
	}
	if err != nil {
		return held, path, fmt.Errorf("read the sessions weg login kept: %w", err)
	}
	if err := json.Unmarshal(raw, &held); err != nil {
		return held, path, fmt.Errorf("%s is not a file weg login wrote: %w", path, err)
	}
	if held.Servers == nil {
		held.Servers = map[string]heldSession{}
	}
	return held, path, nil
}

// keep puts what weg login got for a server in the file, and makes that server
// the one asked from now on. pin is the key it was reached with, where one was
// named for it: without that the next command could not reach the server.
func (o *options) keep(server string, h *heldSession, pin string) error {
	held, path, err := o.readSessions()
	if err != nil {
		return err
	}
	held.Servers[server], held.Current = *h, server
	if werr := writeSessions(path, held, time.Now()); werr != nil || pin == "" {
		return werr
	}
	pins, path, err := o.readPins()
	if err != nil {
		return err
	}
	pins.Servers[server] = pin
	return writePins(path, pins)
}

// writeSessions replaces the file with what is held, less what has run out.
// The directory is the owner's alone and the file readable by nobody else,
// because what it holds signs in as the person (D52). It is written beside
// itself and renamed into place, so that a reader never finds half of it.
func writeSessions(path string, held heldSessions, now time.Time) error {
	for server, h := range held.Servers {
		if h.ended(now) {
			delete(held.Servers, server)
		}
	}
	raw, err := json.MarshalIndent(held, "", "  ")
	if err != nil {
		return err
	}
	return writePrivate(path, append(raw, '\n'))
}

// writePrivate puts a file of weg's own beside itself and renames it into
// place, readable by nobody but the owner, in a directory that is the owner's
// alone. A reader never finds half of it.
func writePrivate(path string, raw []byte) error {
	dir := filepath.Dir(path)
	if merr := os.MkdirAll(dir, 0o700); merr != nil {
		return fmt.Errorf("make the directory to keep %s in: %w", filepath.Base(path), merr)
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("keep %s: %w", filepath.Base(path), err)
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("keep %s: %w", filepath.Base(path), err)
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return fmt.Errorf("keep %s: %w", filepath.Base(path), err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("keep %s: %w", filepath.Base(path), err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("keep %s: %w", filepath.Base(path), err)
	}
	return nil
}

// sessionAt is the session weg login opened at this address, if it is
// still good.
func (o *options) sessionAt(server string, now time.Time) (*heldSession, error) {
	held, _, err := o.readSessions()
	if err != nil {
		return nil, err
	}
	h, ok := held.Servers[server]
	switch {
	case !ok:
		return nil, usageError{fmt.Errorf(
			"not signed in at %s, and no API token: run weg login, or weg login --token with the "+
				"token the first start of weg serve printed. --token and $%s give one for a single "+
				"command", server, tokenEnv)}
	case h.ended(now):
		return nil, usageError{fmt.Errorf(
			"the session weg login opened at %s ended at %s; run weg login again",
			server, h.Expires.Local().Format(time.DateTime))}
	}
	return &h, nil
}
