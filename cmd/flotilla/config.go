package main

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const path = "/stream/v1"

type peer struct {
	Pin      string         `json:"certificate_sha256,omitempty"`
	IPs      []netip.Addr   `json:"addresses"`
	Networks []netip.Prefix `json:"networks"`
}

type config struct {
	Device     string `json:"device"`
	Listen     string `json:"listen,omitempty"`
	Endpoint   string `json:"endpoint,omitempty"`
	Cert       string `json:"cert"`
	Key        string `json:"key"`
	CA         string `json:"ca"`
	Peers      []peer `json:"peers"`
	Padding    string `json:"padding"`
	Batch      int    `json:"batch"`
	Congestion string `json:"congestion"`
}

func fingerprint(der []byte) string { sum := sha256.Sum256(der); return hex.EncodeToString(sum[:]) }

func validPort(s string) bool {
	n, err := strconv.ParseUint(s, 10, 16)
	return err == nil && n > 0
}

func (c *config) validate(server bool) error {
	if c.Device == "" || len(c.Device) > 15 || strings.ContainsAny(c.Device, "/ %:\x00\t\n") {
		return errors.New("invalid TUN name")
	}
	if c.Batch == 0 {
		c.Batch = maxBatch
	}
	if c.Congestion == "" {
		c.Congestion = "system"
	}
	if c.Congestion != "system" && c.Congestion != "bbr" {
		return errors.New("congestion must be system or bbr")
	}
	if c.Padding == "" {
		c.Padding = "balanced"
	}
	if c.Padding != "balanced" && c.Padding != "off" || c.Batch < 1 || c.Batch > maxBatch {
		return errors.New("invalid padding or batch")
	}
	if len(c.Peers) == 0 || len(c.Peers) > 256 {
		return errors.New("expected 1..256 peers")
	}
	if server {
		if _, port, e := net.SplitHostPort(c.Listen); e != nil || !validPort(port) || c.Endpoint != "" {
			return errors.New("server requires listen host:port only")
		}
	} else {
		u, e := url.Parse(c.Endpoint)
		if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(c.Endpoint, "#") || c.Listen != "" || len(c.Peers) != 1 {
			return errors.New("client requires one peer and an https://host[:port] origin only")
		}
		if strings.HasSuffix(u.Host, ":") || u.Port() != "" && !validPort(u.Port()) {
			return errors.New("invalid endpoint port")
		}
	}
	pins, ips := map[string]bool{}, map[netip.Addr]bool{}
	for _, p := range c.Peers {
		b, e := hex.DecodeString(p.Pin)
		if server && (e != nil || len(b) != sha256.Size || p.Pin != strings.ToLower(p.Pin) || pins[p.Pin]) || !server && p.Pin != "" {
			return errors.New("invalid or duplicate client certificate pin")
		}
		pins[p.Pin] = true
		if len(p.IPs) == 0 || len(p.Networks) == 0 || len(p.Networks) > 128 {
			return errors.New("addresses and networks required (max 128 networks)")
		}
		for _, ip := range p.IPs {
			if !ip.IsGlobalUnicast() || ip.Is4In6() || ip.Zone() != "" || ips[ip] {
				return fmt.Errorf("invalid or duplicate peer address %s", ip)
			}
			ips[ip] = true
		}
		for _, n := range p.Networks {
			if !n.IsValid() || n.Addr().Is4In6() || n != n.Masked() {
				return fmt.Errorf("invalid network %s", n)
			}
		}
	}
	return nil
}

func load(file string, server bool) (config, *tls.Config, error) {
	var c config
	f, e := os.Open(file)
	if e != nil {
		return c, nil, e
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if e = dec.Decode(&c); e != nil {
		return c, nil, e
	}
	if dec.Decode(new(any)) != io.EOF {
		return c, nil, errors.New("trailing JSON")
	}
	if e = c.validate(server); e != nil {
		return c, nil, e
	}
	resolve := func(p string) string {
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(filepath.Dir(file), p)
	}
	pair, e := tls.LoadX509KeyPair(resolve(c.Cert), resolve(c.Key))
	if e != nil {
		return c, nil, e
	}
	leaf, e := x509.ParseCertificate(pair.Certificate[0])
	if e != nil {
		return c, nil, e
	}
	now := time.Now()
	if now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) || leaf.IsCA {
		return c, nil, errors.New("expected a currently valid end-entity certificate")
	}
	role := x509.ExtKeyUsageClientAuth
	if server {
		role = x509.ExtKeyUsageServerAuth
	}
	usable := len(leaf.ExtKeyUsage) == 0 && len(leaf.UnknownExtKeyUsage) == 0
	for _, usage := range leaf.ExtKeyUsage {
		usable = usable || usage == role || usage == x509.ExtKeyUsageAny
	}
	if !usable {
		return c, nil, errors.New("certificate does not permit the selected TLS role")
	}
	pem, e := os.ReadFile(resolve(c.CA))
	if e != nil {
		return c, nil, e
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return c, nil, errors.New("CA bundle contains no certificate")
	}
	tc := &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13, SessionTicketsDisabled: true}
	if server {
		tc.ClientCAs = roots
		tc.ClientAuth = tls.VerifyClientCertIfGiven
	} else {
		tc.RootCAs = roots
	}
	return c, tc, nil
}

func (p *peer) allows(client, remote netip.Addr) bool {
	if !remote.IsGlobalUnicast() || remote.Is4In6() {
		return false
	}
	for _, a := range p.IPs {
		if a == client {
			for _, n := range p.Networks {
				if n.Contains(remote) {
					return true
				}
			}
			break
		}
	}
	return false
}
