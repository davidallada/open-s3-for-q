// Package testport picks an address for a server a test starts and stops again.
package testport

import (
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"strconv"
	"strings"
)

// Addr returns a free 127.0.0.1 address with a port below the kernel's ephemeral range. A port
// from ":0" is free only until it is closed: between that and the server's bind, any outgoing
// connection or ":0" listener, from this test or one in another package, can be given it. The
// kernel never hands out a port below the range on its own, so only another explicit bind can.
func Addr() (string, error) {
	b, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range")
	if err != nil {
		return "", err
	}
	low, err := strconv.Atoi(strings.Fields(string(b))[0])
	if err != nil {
		return "", fmt.Errorf("ephemeral port range %q: %w", b, err)
	}
	base := max(low-10000, 1024)
	if low <= base {
		return "", fmt.Errorf("ephemeral port range starts at %d: no port between 1024 and it", low)
	}
	for range 100 {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(base+rand.IntN(low-base)))
		if l, err := net.Listen("tcp", addr); err == nil {
			l.Close()
			return addr, nil
		}
	}
	return "", fmt.Errorf("no free port in %d-%d", base, low-1)
}
