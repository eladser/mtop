package sources

import (
	"net"
	"net/url"
)

// HostPort is the host:port of a server url, the key proxy traffic is
// matched to rows by. A bare host:port (no scheme) comes back as is.
func HostPort(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	if u, err := url.Parse("http://" + raw); err == nil && u.Host != "" {
		return u.Host
	}
	return raw
}

// local reports a server on this machine, the only kind mtop's GPU stats
// and environment say anything about.
func local(hostport string) bool {
	h, _, err := net.SplitHostPort(hostport)
	if err != nil {
		h = hostport
	}
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}
