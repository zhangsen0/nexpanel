package core

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"os"

	"github.com/zhangsen0/nexpanel/internal/config"
	"github.com/zhangsen0/nexpanel/internal/market/proxy"
)

// newProxyDownloader builds the shared streaming downloader with the
// configured proxy chain, host exceptions and optional private CA roots.
func newProxyDownloader(cfg config.Config) *proxy.Downloader {
	opts := proxy.DownloaderOptions{
		AllowedHosts: cfg.Download.AllowedHosts,
		TrustedHosts: cfg.Download.TrustedHosts,
		HTTPProxy:    cfg.Download.HTTPProxy,
	}
	if cfg.Download.CAFile != "" {
		if pem, err := os.ReadFile(cfg.Download.CAFile); err == nil {
			pool, err := x509.SystemCertPool()
			if err != nil || pool == nil {
				pool = x509.NewCertPool()
			}
			if pool.AppendCertsFromPEM(pem) {
				tr := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}}
				opts.HTTPClient = &http.Client{Transport: tr}
			}
		}
	}
	return proxy.NewDownloader(proxy.Config{
		MaxConcurrent:       cfg.Download.MaxConcurrent,
		TimeoutSeconds:      cfg.Download.TimeoutSeconds,
		MaxRedirects:        cfg.Download.MaxRedirects,
		MaxPackageBytes:     cfg.Download.MaxPackageBytes,
		AllowDirectFallback: cfg.Download.AllowDirectFallback,
		Proxies:             convertProxies(cfg.Download.Proxies),
	}, opts)
}
