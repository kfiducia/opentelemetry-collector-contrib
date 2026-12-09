// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package clientutil // import "github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/clientutil"

import (
	"crypto/tls"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configcompression"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configtls"
)

var buildInfo = component.BuildInfo{
	Command: "otelcontribcol",
	Version: "1.0",
}

func TestNewHTTPClient(t *testing.T) {
	hcsEmpty := confighttp.NewDefaultClientConfig()
	hcsEmpty.Keepalive = configoptional.None[confighttp.KeepaliveClientConfig]()
	client1, err := NewHTTPClient(hcsEmpty)
	require.NoError(t, err)
	defaultTransport := &http.Transport{
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   5,
		IdleConnTimeout:       45 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		DisableKeepAlives:     true,
		ForceAttemptHTTP2:     false,
		TLSClientConfig:       &tls.Config{InsecureSkipVerify: false, MinVersion: tls.VersionTLS12},
	}
	if diff := cmp.Diff(
		defaultTransport,
		client1.Transport.(*http.Transport),
		cmpopts.IgnoreUnexported(http.Transport{}, tls.Config{}),
		cmpopts.IgnoreFields(http.Transport{}, "Proxy", "DialContext"),
		// configtls fills CurvePreferences from a map, so the order is not stable.
		cmpopts.IgnoreFields(tls.Config{}, "CurvePreferences"),
	); diff != "" {
		t.Errorf("Mismatched transports -want +got %s", diff)
	}
	assert.Equal(t, time.Duration(0), client1.Timeout)

	idleConnTimeout := 30 * time.Second
	maxIdleConn := 300
	maxIdleConnPerHost := 150
	maxConnPerHost := 250
	hcs := confighttp.NewDefaultClientConfig()
	hcs.Keepalive = configoptional.Some(confighttp.KeepaliveClientConfig{
		IdleConnTimeout:     idleConnTimeout,
		MaxIdleConns:        maxIdleConn,
		MaxIdleConnsPerHost: maxIdleConnPerHost,
	})
	hcs.ReadBufferSize = 100
	hcs.WriteBufferSize = 200
	hcs.Timeout = 10 * time.Second
	hcs.MaxConnsPerHost = maxConnPerHost
	hcs.TLS = configtls.ClientConfig{InsecureSkipVerify: true}
	hcs.ProxyURL = "proxy"

	// The rest are ignored
	hcs.Endpoint = "endpoint"
	hcs.Compression = configcompression.TypeSnappy
	hcs.HTTP2ReadIdleTimeout = 15 * time.Second
	hcs.HTTP2PingTimeout = 20 * time.Second
	client2, err := NewHTTPClient(hcs)
	require.NoError(t, err)
	expectedTransport := &http.Transport{
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ReadBufferSize:        100,
		WriteBufferSize:       200,
		MaxIdleConns:          maxIdleConn,
		MaxIdleConnsPerHost:   maxIdleConnPerHost,
		MaxConnsPerHost:       maxConnPerHost,
		IdleConnTimeout:       idleConnTimeout,
		ForceAttemptHTTP2:     false,
		TLSClientConfig:       &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12},
	}
	if diff := cmp.Diff(
		expectedTransport,
		client2.Transport.(*http.Transport),
		cmpopts.IgnoreUnexported(http.Transport{}, tls.Config{}),
		cmpopts.IgnoreFields(http.Transport{}, "Proxy", "DialContext"),
		// configtls fills CurvePreferences from a map, so the order is not stable.
		cmpopts.IgnoreFields(tls.Config{}, "CurvePreferences"),
	); diff != "" {
		t.Errorf("Mismatched transports -want +got %s", diff)
	}
	assert.Equal(t, 10*time.Second, client2.Timeout)

	// Checking that the client config can receive ProxyUrl and
	// it will be passed to the http client.
	hcsForC3 := confighttp.NewDefaultClientConfig()
	hcsForC3.ReadBufferSize = 100
	hcsForC3.WriteBufferSize = 200
	hcsForC3.Timeout = 10 * time.Second
	hcsForC3.Keepalive = configoptional.Some(confighttp.KeepaliveClientConfig{
		IdleConnTimeout:     idleConnTimeout,
		MaxIdleConns:        maxIdleConn,
		MaxIdleConnsPerHost: maxIdleConnPerHost,
	})
	hcsForC3.MaxConnsPerHost = maxConnPerHost
	hcsForC3.TLS = configtls.ClientConfig{InsecureSkipVerify: true}
	hcsForC3.ProxyURL = "http://datadog-proxy.myorganization.com:3128"

	// The rest are ignored
	hcsForC3.Endpoint = "endpoint"
	hcsForC3.Compression = configcompression.TypeSnappy
	hcsForC3.HTTP2ReadIdleTimeout = 15 * time.Second
	hcsForC3.HTTP2PingTimeout = 20 * time.Second
	ddURL, _ := url.Parse("https://datadoghq.com")
	parsedProxy, _ := url.Parse("http://datadog-proxy.myorganization.com:3128")
	client3, err := NewHTTPClient(hcsForC3)
	require.NoError(t, err)
	tr3 := client3.Transport.(*http.Transport)
	url3, _ := tr3.Proxy(&http.Request{
		URL: ddURL,
	})
	assert.Equal(t, url3, parsedProxy)

	// Checking that the client config can receive ProxyUrl to override the
	// environment variable.
	t.Setenv("HTTPS_PROXY", "http://datadog-proxy-from-env.myorganization.com:3128")
	client4, err := NewHTTPClient(hcsForC3)
	require.NoError(t, err)
	tr4 := client4.Transport.(*http.Transport)
	url4, _ := tr4.Proxy(&http.Request{
		URL: ddURL,
	})
	assert.Equal(t, url4, parsedProxy)

	// Checking that in the absence of ProxyUrl in the client config, the
	// environment variable is used for the http proxy.
	hcsForC5 := confighttp.NewDefaultClientConfig()
	hcsForC5.ReadBufferSize = 100
	hcsForC5.WriteBufferSize = 200
	hcsForC5.Timeout = 10 * time.Second
	hcsForC5.Keepalive = configoptional.Some(confighttp.KeepaliveClientConfig{
		IdleConnTimeout:     idleConnTimeout,
		MaxIdleConns:        maxIdleConn,
		MaxIdleConnsPerHost: maxIdleConnPerHost,
	})
	hcsForC5.MaxConnsPerHost = maxConnPerHost
	hcsForC5.TLS = configtls.ClientConfig{InsecureSkipVerify: true}

	// The rest are ignored
	hcsForC5.Endpoint = "endpoint"
	hcsForC5.Compression = configcompression.TypeSnappy
	hcsForC5.HTTP2ReadIdleTimeout = 15 * time.Second
	hcsForC5.HTTP2PingTimeout = 20 * time.Second
	parsedEnvProxy, _ := url.Parse("http://datadog-proxy-from-env.myorganization.com:3128")
	client5, err := NewHTTPClient(hcsForC5)
	require.NoError(t, err)
	tr5 := client5.Transport.(*http.Transport)
	url5, _ := tr5.Proxy(&http.Request{
		URL: ddURL,
	})
	assert.Equal(t, url5, parsedEnvProxy)
}

func TestNewHTTPTransportTLSSettings(t *testing.T) {
	hcs := confighttp.NewDefaultClientConfig()
	hcs.TLS = configtls.ClientConfig{
		Config: configtls.Config{
			MinVersion: "1.2",
			MaxVersion: "1.3",
			CipherSuites: []string{
				"TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256",
				"TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256",
			},
			CurvePreferences: []string{"X25519", "P256"},
		},
		ServerName: "datadoghq.com",
	}
	transport, err := NewHTTPTransport(hcs)
	require.NoError(t, err)
	assert.Equal(t, uint16(tls.VersionTLS12), transport.TLSClientConfig.MinVersion)
	assert.Equal(t, uint16(tls.VersionTLS13), transport.TLSClientConfig.MaxVersion)
	assert.Equal(t, []uint16{
		tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
		tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
	}, transport.TLSClientConfig.CipherSuites)
	assert.Equal(t, []tls.CurveID{tls.X25519, tls.CurveP256}, transport.TLSClientConfig.CurvePreferences)
	assert.Equal(t, "datadoghq.com", transport.TLSClientConfig.ServerName)
	assert.False(t, transport.TLSClientConfig.InsecureSkipVerify)
}

func TestNewHTTPTransportInsecure(t *testing.T) {
	// tls::insecure makes configtls return no TLS config; the transport must still honor insecure_skip_verify.
	hcs := confighttp.NewDefaultClientConfig()
	hcs.TLS = configtls.ClientConfig{Insecure: true, InsecureSkipVerify: true}
	transport, err := NewHTTPTransport(hcs)
	require.NoError(t, err)
	require.NotNil(t, transport.TLSClientConfig)
	assert.True(t, transport.TLSClientConfig.InsecureSkipVerify)
}

func TestNewHTTPTransportInvalidTLS(t *testing.T) {
	tests := []struct {
		name string
		tls  configtls.ClientConfig
		err  string
	}{
		{
			name: "unknown cipher suite",
			tls:  configtls.ClientConfig{Config: configtls.Config{CipherSuites: []string{"NOT_A_SUITE"}}},
			err:  `invalid TLS cipher suite: "NOT_A_SUITE"`,
		},
		{
			name: "unknown min version",
			tls:  configtls.ClientConfig{Config: configtls.Config{MinVersion: "1.4"}},
			err:  "invalid TLS min_version",
		},
		{
			name: "missing CA file",
			tls:  configtls.ClientConfig{Config: configtls.Config{CAFile: filepath.Join(t.TempDir(), "missing.pem")}},
			err:  "failed to load CA",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hcs := confighttp.NewDefaultClientConfig()
			hcs.TLS = tt.tls
			_, err := NewHTTPTransport(hcs)
			require.ErrorContains(t, err, tt.err)
			_, err = NewHTTPClient(hcs)
			require.ErrorContains(t, err, tt.err)
			_, err = CreateAPIClient(buildInfo, "https://api.datadoghq.com", hcs)
			require.ErrorContains(t, err, tt.err)
		})
	}
}

// TestNewHTTPClientTLSHandshake checks the TLS settings on the wire: the cipher
// suites the client offers, the protocol version it accepts, and the CA it trusts.
func TestNewHTTPClientTLSHandshake(t *testing.T) {
	var offered []uint16
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	server.TLS = &tls.Config{
		MaxVersion: tls.VersionTLS12,
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			offered = hello.CipherSuites
			return nil, nil
		},
	}
	server.StartTLS()
	defer server.Close()

	caFile := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600))

	get := func(tlsCfg configtls.ClientConfig) error {
		hcs := confighttp.NewDefaultClientConfig()
		hcs.TLS = tlsCfg
		client, err := NewHTTPClient(hcs)
		require.NoError(t, err)
		resp, err := client.Get(server.URL)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}

	gcmOnly := []string{"TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256", "TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256"}
	require.NoError(t, get(configtls.ClientConfig{Config: configtls.Config{CAFile: caFile, CipherSuites: gcmOnly}}))
	// TLS 1.3 suites are not configurable and are always offered; only compare the TLS 1.2 ones.
	tls12Offered := slices.DeleteFunc(slices.Clone(offered), func(id uint16) bool {
		return id == tls.TLS_AES_128_GCM_SHA256 || id == tls.TLS_AES_256_GCM_SHA384 || id == tls.TLS_CHACHA20_POLY1305_SHA256
	})
	assert.ElementsMatch(t, []uint16{
		tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
		tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
	}, tls12Offered, "only the configured TLS 1.2 cipher suites must be offered")

	// The server only speaks TLS 1.2, so a client with min_version 1.3 must fail.
	require.ErrorContains(t, get(configtls.ClientConfig{Config: configtls.Config{CAFile: caFile, MinVersion: "1.3"}}), "protocol version")

	// Without ca_file the test server's self-signed certificate is not trusted.
	var certErr *tls.CertificateVerificationError
	require.ErrorAs(t, get(configtls.ClientConfig{}), &certErr)
}

func TestUserAgent(t *testing.T) {
	assert.Equal(t, "otelcontribcol/1.0", UserAgent(buildInfo))
}

func TestDDHeaders(t *testing.T) {
	header := http.Header{}
	apiKey := "apikey"
	SetDDHeaders(header, buildInfo, apiKey)
	assert.Equal(t, header.Get("DD-Api-Key"), apiKey)
	assert.Equal(t, "otelcontribcol/1.0", header.Get("USer-Agent"))
}
