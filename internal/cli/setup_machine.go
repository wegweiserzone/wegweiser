package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/config"
)

// serviceUnit is the unit the package installs, the only one weg setup works on.
const serviceUnit = "wegweiser.service"

// machine is everything weg setup touches beside the server's API, so that a
// test can stand in for it.
type machine struct {
	root     bool
	hostname string
	// person called sudo, and is nil where root did the asking.
	person *user.User
	// config is the file the unit hands the service, and dropIn what adds to the
	// unit until the next boot.
	config, dropIn string

	systemctl func(ctx context.Context, args ...string) (string, error)
	// journal is the last the service said since then.
	journal func(ctx context.Context, since time.Time) string
	// addresses are the ones the machine reaches the rest of the world from,
	// one IPv4 and one IPv6 at most, each with its network.
	addresses func(ctx context.Context) []netip.Prefix
	// free reports whether DNS could be answered on the address.
	free func(ctx context.Context, address string) error
	// login keeps the token for whoever will run weg here, and says who that is.
	login func(ctx context.Context, server, pin, token string) (string, error)
}

func thisMachine(ctx context.Context) *machine {
	m := &machine{
		root:   os.Geteuid() == 0,
		config: config.DefaultPath,
		dropIn: "/run/systemd/system/" + serviceUnit + ".d/weg-setup.conf",
		systemctl: func(ctx context.Context, args ...string) (string, error) {
			return runTool(exec.CommandContext(ctx, "systemctl", args...))
		},
		journal: func(ctx context.Context, since time.Time) string {
			said, err := runTool(exec.CommandContext(ctx, "journalctl", "--unit", serviceUnit, "--identifier", "weg", //nolint:gosec // G204: a time is all that varies
				"--since", "@"+strconv.FormatInt(since.Unix(), 10), "--lines", "5", "--output", "cat", "--no-pager"))
			if err != nil {
				return ""
			}
			return said
		},
		addresses: mainAddresses,
		free:      canAnswer,
	}
	if h, err := os.Hostname(); err == nil {
		m.hostname, _, _ = strings.Cut(h, ".")
	}
	if name := os.Getenv("SUDO_USER"); name != "" && name != "root" {
		m.person = account(ctx, name)
	}
	m.login = m.loginHere
	return m
}

// account finds a user of this machine, and nil where there is none. weg is a
// static binary, in which os/user reads /etc/passwd alone. getent asks where the
// accounts of a directory come from as well, such as SSSD.
func account(ctx context.Context, name string) *user.User {
	if u, err := user.Lookup(name); err == nil {
		return u
	}
	said, err := runTool(exec.CommandContext(ctx, "getent", "passwd", "--", name)) //nolint:gosec // G204: the name sudo says called it
	// name, password, uid, gid, comment, home, shell
	f := strings.Split(said, ":")
	if err != nil || len(f) != 7 {
		return nil
	}
	return &user.User{Username: f[0], Uid: f[2], Gid: f[3], HomeDir: f[5]}
}

// runTool runs a command and returns what it wrote. A failure carries what the
// command said about it.
func runTool(cmd *exec.Cmd) (string, error) {
	out, err := cmd.CombinedOutput()
	said := strings.TrimSpace(string(out))
	if err != nil {
		return said, fmt.Errorf("%s: %w: %s", strings.Join(cmd.Args, " "), err, said)
	}
	return said, nil
}

// writeConfig puts raw where the configuration is. A link stays one, and a file
// keeps its mode and owner: under a unit of the administrator's own the service
// may read it as a user that is not root.
func writeConfig(path string, raw []byte) error {
	was, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return writePrivate(path, raw)
	}
	if err != nil {
		return err
	}
	if path, err = filepath.EvalSymlinks(path); err != nil {
		return err
	}
	err = writePrivate(path, raw)
	if err != nil {
		return err
	}
	if owner, ok := was.Sys().(*syscall.Stat_t); ok {
		err = os.Chown(path, int(owner.Uid), int(owner.Gid))
	}
	return errors.Join(err, os.Chmod(path, was.Mode().Perm()))
}

// othersRead reports whether every user of this machine may read the file.
func othersRead(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().Perm()&0o004 != 0
}

// loginHere runs weg login --token for root, and for the person who called
// sudo as that person: a file in somebody's home directory is theirs to write.
func (m *machine) loginHere(ctx context.Context, server, pin, token string) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	args := []string{"login", "--token", "--server", server}
	if pin != "" {
		args = append(args, "--fingerprint", pin)
	}
	who, whose := []*user.User{nil}, "root"
	if m.person != nil {
		who, whose = append(who, m.person), m.person.Username+" and root"
	}
	for _, u := range who {
		cmd := exec.CommandContext(ctx, self, args...)
		cmd.Stdin = strings.NewReader(token + "\n")
		if u != nil {
			uid, uerr := strconv.ParseUint(u.Uid, 10, 32)
			gid, gerr := strconv.ParseUint(u.Gid, 10, 32)
			if err := errors.Join(uerr, gerr); err != nil {
				return "", err
			}
			cmd.Dir = "/"
			cmd.Env = []string{"HOME=" + u.HomeDir, "USER=" + u.Username, "PATH=" + os.Getenv("PATH")}
			cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}}
		}
		if _, err := runTool(cmd); err != nil {
			return "", err
		}
	}
	return whose, nil
}

// kept is where to look for what weg login kept before: with the person who
// called sudo, whose file root can read.
func (m *machine) kept(opts *options) *options {
	if m.person == nil {
		return opts
	}
	theirs := *opts
	theirs.configDir = filepath.Join(m.person.HomeDir, ".config", "wegweiser")
	return &theirs
}

// canAnswer tries the address with both transports and lets go of it again.
func canAnswer(ctx context.Context, address string) error {
	var lc net.ListenConfig
	udp, err := lc.ListenPacket(ctx, "udp", address)
	if err != nil {
		return err
	}
	defer udp.Close()
	tcp, err := lc.Listen(ctx, "tcp", address)
	if err != nil {
		return err
	}
	return tcp.Close()
}

// mainAddresses asks the kernel which address it would send from. Connecting a
// datagram socket sends nothing, so the documentation addresses do.
func mainAddresses(ctx context.Context) []netip.Prefix {
	held, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	fleeting := fleetingAddresses()

	var out []netip.Prefix
	for _, far := range []string{"192.0.2.1:9", "[2001:db8::1]:9"} {
		conn, err := new(net.Dialer).DialContext(ctx, "udp", far)
		if err != nil {
			continue
		}
		from, perr := netip.ParseAddrPort(conn.LocalAddr().String())
		conn.Close()
		if perr != nil || !from.Addr().IsGlobalUnicast() {
			continue
		}
		for _, a := range held {
			p, err := netip.ParsePrefix(a.String())
			if err != nil || fleeting[p.Addr()] {
				continue
			}
			// The same address, or the lasting one beside a temporary one.
			if p.Addr() == from.Addr() || (fleeting[from.Addr()] && p.Contains(from.Addr())) {
				out = append(out, p)
				break
			}
		}
	}
	return out
}

// fleetingAddresses are the IPv6 addresses that go away by themselves: the
// temporary ones of RFC 8981, which the kernel prefers to send from, and the
// deprecated ones. No name server is told to clients under one of those.
func fleetingAddresses() map[netip.Addr]bool {
	const temporary, deprecated = 0x01, 0x20
	out := map[netip.Addr]bool{}
	raw, err := os.ReadFile("/proc/net/if_inet6")
	if err != nil {
		return out
	}
	// address, interface, prefix length, scope, flags, name
	for line := range strings.Lines(string(raw)) {
		f := strings.Fields(line)
		if len(f) != 6 || len(f[0]) != 32 {
			continue
		}
		var groups []string
		for i := 0; i < 32; i += 4 {
			groups = append(groups, f[0][i:i+4])
		}
		addr, aerr := netip.ParseAddr(strings.Join(groups, ":"))
		flags, ferr := strconv.ParseUint(f[4], 16, 32)
		if aerr == nil && ferr == nil && flags&(temporary|deprecated) != 0 {
			out[addr] = true
		}
	}
	return out
}
