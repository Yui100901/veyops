package registryapi

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"os"
)

// ExtraCA extends the system trust store with the deployment's existing private CA bundle.
func ExtraCA(file string) (http.RoundTripper, error) {
	if file == "" {
		return nil, nil
	}
	data, e := os.ReadFile(file)
	if e != nil {
		return nil, e
	}
	roots, e := x509.SystemCertPool()
	if e != nil {
		return nil, e
	}
	if !roots.AppendCertsFromPEM(data) {
		return nil, errors.New("registry CA file contains no certificates")
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	return tr, nil
}
