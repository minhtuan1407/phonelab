// Forced SSH command in the admin chroot. The sender cannot select paths or run a shell.
package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func install(dir, service string, src io.Reader) error {
	if service != "camera" && service != "photo" {
		return errors.New("unknown service")
	}
	const limit = 32768
	data, err := io.ReadAll(io.LimitReader(src, limit+1))
	if err != nil || len(data) > limit {
		return errors.New("invalid bundle size")
	}
	pair, err := tls.X509KeyPair(data, data)
	if err != nil {
		return errors.New("invalid certificate or key")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return err
	}
	name := service + ".lab.example.org"
	if len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != name || time.Until(leaf.NotAfter) < time.Hour {
		return errors.New("wrong name or expiry")
	}
	opts := x509.VerifyOptions{DNSName: name, Intermediates: x509.NewCertPool()}
	for _, der := range pair.Certificate[1:] {
		ca, err := x509.ParseCertificate(der)
		if err != nil {
			return err
		}
		opts.Intermediates.AddCert(ca)
	}
	if _, err := leaf.Verify(opts); err != nil {
		return err
	}
	path := filepath.Join(dir, service+".pem")
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return nil
	}
	f, err := os.CreateTemp(dir, ".tls-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func main() {
	peer := strings.Fields(os.Getenv("SSH_CONNECTION"))
	if len(peer) != 4 || peer[0] != "10.77.0.1" || peer[2] != "10.77.0.12" {
		os.Exit(1)
	}
	if err := install("/native/config/camera/private", os.Getenv("SSH_ORIGINAL_COMMAND"), os.Stdin); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
