package dns

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// loadWindow is how often the load state is decided.
//
// It is a cadence rather than a policy: it says how quickly the switch follows
// the traffic, not who is affected by it (D37).
const loadWindow = time.Second

// SO_MEMINFO answers with the memory counters of one socket. The last of them
// is sk_drops, the datagrams the kernel discarded on it, and it is the only one
// this server asks about.
const (
	memInfoVars  = 9
	memInfoDrops = 8
)

// loadMeter reports whether the kernel is throwing queries away.
//
// A window in which a socket's drop counter moved, and with it the count of full
// receive buffers, is a window this machine could not serve, which is what D38
// and D71 settle as the meaning of load here. Both are facts the kernel keeps
// rather than numbers anybody picked, and reading them costs one getsockopt per
// socket and two small files per window. Nothing here runs on the path of a
// query.
type loadMeter struct {
	sockets []*net.UDPConn

	// drops is what each socket's counter read at the end of the last window.
	// Only the goroutine running the windows touches it.
	drops []uint32

	// overflows is where the kernel counts the datagrams it found no room for,
	// and overflowed is what that read at the end of the last window.
	overflows  []*os.File
	overflowed uint64

	under atomic.Bool

	// report is how the one fault this has gets out: a kernel that will not
	// answer. Said once and then never again, because a server repeating it
	// every second is a server whose log nobody reads.
	report func(error)
	silent bool

	stop chan struct{}
	done chan struct{}
}

// newLoadMeter returns a meter watching the sockets a server bound.
func newLoadMeter(sockets []*net.UDPConn, report func(error)) *loadMeter {
	m := &loadMeter{
		sockets: sockets,
		drops:   make([]uint32, len(sockets)),
		report:  report,
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}

	// Seeded here, so that a socket which lost datagrams before anybody was
	// watching does not read as a socket losing them now.
	for i, conn := range sockets {
		if drops, err := socketDrops(conn); err == nil {
			m.drops[i] = drops
		}
	}

	var err error
	if m.overflows, err = openOverflows(); err != nil {
		m.fail(err)
	} else if n, rerr := readOverflows(m.overflows); rerr == nil {
		m.overflowed = n
	}
	return m
}

// underLoad reports the state as the last window left it.
func (m *loadMeter) underLoad() bool { return m.under.Load() }

// run decides the state once a window until the meter is stopped.
func (m *loadMeter) run() {
	defer close(m.done)

	tick := time.NewTicker(loadWindow)
	defer tick.Stop()

	for {
		select {
		case <-m.stop:
			return
		case <-tick.C:
			m.window()
		}
	}
}

// close stops the windows and waits for the goroutine running them.
func (m *loadMeter) close() {
	close(m.stop)
	<-m.done
	for _, f := range m.overflows {
		f.Close()
	}
}

// window decides the state for the window that has just ended.
func (m *loadMeter) window() {
	if m.silent || len(m.sockets) == 0 {
		return
	}

	dropping := false
	for i, conn := range m.sockets {
		drops, err := socketDrops(conn)
		if err != nil {
			m.fail(err)
			return
		}

		// Any change at all, rather than an increase: the counter is 32 bits
		// and wraps, and either way what moved it is a query that never
		// reached this server.
		if drops != m.drops[i] {
			dropping = true
		}
		m.drops[i] = drops
	}

	// A socket drops what arrives broken too, and that is nobody's load (D71).
	overflowed, err := readOverflows(m.overflows)
	if err != nil {
		m.fail(err)
		return
	}
	m.under.Store(dropping && overflowed != m.overflowed)
	m.overflowed = overflowed
}

// fail gives up on a kernel that will not say. That leaves this server answering
// everybody, which is what it did before it had cookies at all.
func (m *loadMeter) fail(err error) {
	m.silent = true
	m.under.Store(false)
	if m.report != nil {
		m.report(fmt.Errorf(
			"dns: the kernel will not say how many queries it dropped, so a client "+
				"without a cookie is never refused: %w", err))
	}
}

// openOverflows opens the files the kernel counts full receive buffers in. They
// are kept open, because a server that has run out of file descriptors could not
// open them, and has to go on telling whether it is under load.
func openOverflows() ([]*os.File, error) {
	var files []*os.File
	for _, name := range []string{"/proc/self/net/snmp", "/proc/self/net/snmp6"} {
		f, err := os.Open(name)
		switch {
		case err == nil:
			files = append(files, f)
		case !errors.Is(err, fs.ErrNotExist): // a kernel without IPv6 has no snmp6
			return files, err
		}
	}
	return files, nil
}

// readOverflows returns how many datagrams the kernel has discarded because the
// receive buffer they belong in was full, on every UDP socket of this machine.
func readOverflows(files []*os.File) (uint64, error) {
	var (
		total uint64
		found bool
	)
	for _, f := range files {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return 0, err
		}
		text, err := io.ReadAll(f)
		if err != nil {
			return 0, err
		}
		if n, ok := rcvbufErrors(string(text)); ok {
			total += n
			found = true
		}
	}
	if !found {
		return 0, errors.New("no RcvbufErrors in /proc/self/net/snmp or snmp6")
	}
	return total, nil
}

// rcvbufErrors finds the counter in either layout: for IPv4 a line of names above
// a line of values, for IPv6 a name and its value on one line.
func rcvbufErrors(text string) (uint64, bool) {
	var names []string
	for line := range strings.Lines(text) {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		value := ""
		switch {
		case fields[0] == "Udp6RcvbufErrors" && len(fields) == 2:
			value = fields[1]
		case fields[0] == "Udp:" && names == nil:
			names = fields
			continue
		case fields[0] == "Udp:":
			if i := slices.Index(names, "RcvbufErrors"); i > 0 && i < len(fields) {
				value = fields[i]
			}
		default:
			continue
		}
		n, err := strconv.ParseUint(value, 10, 64)
		return n, err == nil
	}
	return 0, false
}

// socketDrops returns how many datagrams the kernel has discarded on a socket
// since it was opened.
//
// SO_MEMINFO arrived in Linux 4.14 and x/sys/unix has no typed accessor for
// it, so the option is read as the array of counters it is. An older kernel
// answers ENOPROTOOPT, which [loadMeter.window] treats as the kernel declining
// to say.
func socketDrops(conn *net.UDPConn) (uint32, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}

	var (
		info  [memInfoVars]uint32
		errno syscall.Errno
	)
	if cerr := raw.Control(func(fd uintptr) {
		size := uint32(unsafe.Sizeof(info))
		_, _, errno = unix.Syscall6(unix.SYS_GETSOCKOPT, fd,
			uintptr(unix.SOL_SOCKET), uintptr(unix.SO_MEMINFO),
			uintptr(unsafe.Pointer(&info[0])), uintptr(unsafe.Pointer(&size)), 0)
	}); cerr != nil {
		return 0, cerr
	}
	if errno != 0 {
		return 0, errno
	}
	return info[memInfoDrops], nil
}

// UnderLoad reports whether the kernel is dropping queries this server did not
// get to in time, which is what D38 and D71 settle as the meaning of load.
//
// It is the state the last window left, so it is at most a window out of date
// and never a judgement made per query. A server that is not running is not
// under load.
func (s *Server) UnderLoad() bool {
	if meter := s.load.Load(); meter != nil {
		return meter.underLoad()
	}
	return false
}
