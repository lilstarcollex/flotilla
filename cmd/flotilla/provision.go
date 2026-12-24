package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Bootstrap a closed deployment. The signing key lives only during this call.
func provision(args []string) error {
	f := flag.NewFlagSet("init", flag.ContinueOnError)
	dir := f.String("dir", "secrets", "new private output directory")
	host := f.String("host", "", "server DNS name or IP without port")
	port := f.Int("port", 443, "HTTPS port")
	count := f.Int("peers", 1, "number of clients (1..200)")
	cc := f.String("congestion", "system", "outer TCP congestion control: system or bbr")
	nets := f.String("networks", "10.73.0.1/32,fd73::1/128", "allowed remote prefixes, comma separated")
	if e := f.Parse(args); e != nil {
		return e
	}
	if *cc != "system" && *cc != "bbr" {
		return fmt.Errorf("congestion must be system or bbr")
	}
	if *host == "" || strings.ContainsAny(*host, " \t/\\?#@%[]*") || strings.Contains(*host, ":") && net.ParseIP(*host) == nil ||
		*count < 1 || *count > 200 || *port < 1 || *port > 65535 || f.NArg() != 0 {
		return fmt.Errorf("init requires -host HOST, a valid port and 1..200 peers")
	}
	var networks []netip.Prefix
	for _, s := range strings.Split(*nets, ",") {
		n, e := netip.ParsePrefix(strings.TrimSpace(s))
		if e != nil {
			return e
		}
		if n.Masked() != n || n.Addr().Is4In6() {
			return fmt.Errorf("expected a canonical prefix: %s", s)
		}
		networks = append(networks, n)
	}
	if e := os.Mkdir(*dir, 0700); e != nil {
		return e
	}
	now := time.Now()
	cert := func(name string) *x509.Certificate {
		return &x509.Certificate{Subject: pkix.Name{CommonName: name}, NotBefore: now.Add(-5 * time.Minute), NotAfter: now.Add(90 * 24 * time.Hour), BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature}
	}
	root := cert("Private transport CA")
	root.IsCA = true
	root.MaxPathLenZero = true
	root.KeyUsage = x509.KeyUsageCertSign
	pub, key, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		return e
	}
	der, e := x509.CreateCertificate(rand.Reader, root, root, pub, key)
	if e != nil {
		return e
	}
	ca, e := x509.ParseCertificate(der)
	if e != nil {
		return e
	}
	issue := func(name string, server bool) (string, error) {
		leaf := cert(name)
		if server {
			leaf.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
			if ip := net.ParseIP(*host); ip != nil {
				leaf.IPAddresses = []net.IP{ip}
			} else {
				leaf.DNSNames = []string{*host}
			}
		} else {
			leaf.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		}
		pub, priv, e := ed25519.GenerateKey(rand.Reader)
		if e != nil {
			return "", e
		}
		b, e := x509.CreateCertificate(rand.Reader, leaf, ca, pub, key)
		if e != nil {
			return "", e
		}
		pk, e := x509.MarshalPKCS8PrivateKey(priv)
		if e != nil {
			return "", e
		}
		dest := filepath.Join(*dir, name)
		if e = os.Mkdir(dest, 0700); e != nil {
			return "", e
		}
		for file, block := range map[string]*pem.Block{
			"ca.pem": {Type: "CERTIFICATE", Bytes: der}, "cert.pem": {Type: "CERTIFICATE", Bytes: b}, "key.pem": {Type: "PRIVATE KEY", Bytes: pk},
		} {
			if e = os.WriteFile(filepath.Join(dest, file), pem.EncodeToMemory(block), 0600); e != nil {
				return "", e
			}
		}
		return fingerprint(b), nil
	}
	save := func(name string, c config) error {
		if e := c.validate(name == "server"); e != nil {
			return e
		}
		data, e := json.MarshalIndent(c, "", "  ")
		if e != nil {
			return e
		}
		return os.WriteFile(filepath.Join(*dir, name, "config.json"), append(data, '\n'), 0600)
	}
	base := config{Device: "fl0", Cert: "cert.pem", Key: "key.pem", CA: "ca.pem", Padding: "balanced", Batch: maxBatch, Congestion: *cc}
	if _, e = issue("server", true); e != nil {
		return e
	}
	server := base
	server.Listen = net.JoinHostPort("", strconv.Itoa(*port))
	for i := 1; i <= *count; i++ {
		name := fmt.Sprintf("client-%d", i)
		pin, e := issue(name, false)
		if e != nil {
			return e
		}
		p := peer{IPs: []netip.Addr{netip.AddrFrom4([4]byte{10, 73, 0, byte(i + 1)}), netip.MustParseAddr(fmt.Sprintf("fd73::%x", i+1))}, Networks: networks}
		client := base
		client.Endpoint = "https://" + net.JoinHostPort(*host, strconv.Itoa(*port))
		client.Peers = []peer{p}
		if e = save(name, client); e != nil {
			return e
		}
		p.Pin = pin
		server.Peers = append(server.Peers, p)
	}
	return save("server", server)
}
