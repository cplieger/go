package httpserver_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/cplieger/go/httpserver/v3"
)

// appSettings is what an app reads before it starts the listener: its three
// addresses, its stored settings and where its key files live.
type appSettings struct {
	Routes         http.Handler
	Logger         *slog.Logger
	HTTPSAddr      string // LISTEN_ADDR
	PlainAddr      string // PLAIN_LISTEN_ADDR
	OpsAddr        string // OPS_LISTEN_ADDR
	CertDir        string
	TrustBundle    string
	FixedName      string
	OpsHosts       []string
	TrustedProxies []string
	PublicURLs     []string
	Aliases        []string
	HSTSMaxAge     time.Duration
}

// startedApp is a started listener: its stores, the refused settings
// positions for the app's conditions, and serve, which runs RunWithOps and
// then the start's cleanup.
type startedApp struct {
	Certs        *httpserver.Certs
	Trusted      *httpserver.TrustedProxies
	serve        func(ctx context.Context) error
	ProxyRefused []int
	HostsRefused httpserver.AuthorityRefusals
	HTTPSPort    int
}

// startApp is the worked wiring order: settings, the address check, the
// certificates, the three binds, the two gated chains, then RunWithOps. One
// cleanup function undoes every step that succeeded, on a failed start and
// after RunWithOps returns.
func startApp(ctx context.Context, s appSettings) (app *startedApp, err error) {
	var listeners []net.Listener
	var certs *httpserver.Certs
	var trusted *httpserver.TrustedProxies
	// The ops listener closes when its listen context ends, and RunWithOps
	// serves it only while that context lives.
	opsCtx, closeOps := context.WithCancel(ctx)
	cleanup := func(cause error) error {
		errs := []error{cause}
		for _, ln := range listeners {
			errs = append(errs, ln.Close())
		}
		closeOps()
		if certs != nil {
			errs = append(errs, certs.Close())
		}
		if trusted != nil {
			errs = append(errs, trusted.Close())
		}
		return errors.Join(errs...)
	}
	defer func() {
		if err != nil {
			err = cleanup(err)
		}
	}()

	// 1. Read the settings; a refused entry is a condition, never a failed start.
	trusted, proxyRefused := httpserver.NewTrustedProxies(ctx, s.TrustedProxies, s.Logger)
	authorities, hostsRefused := httpserver.NewAuthorities(s.PublicURLs, s.Aliases)

	// 2. Check the addresses before anything is built or bound.
	httpsSetting := httpserver.ListenSetting{Name: "LISTEN_ADDR", Addr: s.HTTPSAddr}
	plainSetting := httpserver.ListenSetting{Name: "PLAIN_LISTEN_ADDR", Addr: s.PlainAddr}
	opsSetting := httpserver.ListenSetting{Name: "OPS_LISTEN_ADDR", Addr: s.OpsAddr}
	if err := httpserver.CheckListenAddrs(httpsSetting, plainSetting, opsSetting); err != nil {
		return nil, err
	}

	// 3. Build the certificates, binding nothing.
	certs, err = httpserver.OpenCerts(ctx, httpserver.CertConfig{
		Dir: s.CertDir, TrustBundleFile: s.TrustBundle, FixedName: s.FixedName, Logger: s.Logger,
	}, authorities)
	if err != nil {
		return nil, err
	}

	// 4. Bind the HTTPS, HTTP and ops ports.
	httpsLn, err := httpserver.ListenTLS(ctx, httpsSetting, certs)
	if err != nil {
		return nil, err
	}
	listeners = append(listeners, httpsLn)
	plainLn, err := httpserver.Listen(ctx, plainSetting)
	if err != nil {
		return nil, err
	}
	listeners = append(listeners, plainLn)
	ops, err := httpserver.ListenOps(opsCtx, httpserver.OpsConfig{
		Setting: opsSetting.Name, Addr: opsSetting.Addr, Hosts: s.OpsHosts, Logger: s.Logger,
		Metrics: http.NotFoundHandler(), Healthz: okHandler(), Readyz: okHandler(),
	})
	if err != nil {
		return nil, err
	}
	httpsPort := httpsLn.Addr().(*net.TCPAddr).Port

	// 5. Chain each product port: Logging, Recoverer, the gate, the routes.
	cfg := httpserver.GateConfig{
		Certs:   certs,
		Trusted: trusted,
		CredentialNames: func() httpserver.CredentialNames {
			return httpserver.CredentialNames{Cookies: []string{"sid"}, QueryParams: []string{"apikey"}}
		},
		HSTS:   httpserver.HSTS{MaxAge: s.HSTSMaxAge},
		Logger: s.Logger,
	}
	httpsGate, err := httpserver.HTTPSGate(cfg)
	if err != nil {
		return nil, err
	}
	httpGate, err := httpserver.HTTPGate(cfg, httpsPort)
	if err != nil {
		return nil, err
	}
	chain := func(gate httpserver.Middleware) *http.Server {
		return httpserver.New(httpserver.Chain(s.Routes,
			httpserver.Logging(httpserver.WithLogger(s.Logger)),
			httpserver.Recoverer(httpserver.WithRecoverLogger(s.Logger)),
			gate))
	}

	// 6. Serve; RunWithOps owns the listeners from here, and 9. the same
	// cleanup runs once it returns.
	listeners = nil
	return &startedApp{
		Certs: certs, Trusted: trusted, ProxyRefused: proxyRefused, HostsRefused: hostsRefused, HTTPSPort: httpsPort,
		serve: func(ctx context.Context) error {
			return cleanup(httpserver.RunWithOps(ctx, ops,
				httpserver.Served{Server: chain(httpsGate), Listener: httpsLn},
				httpserver.Served{Server: chain(httpGate), Listener: plainLn}))
		},
	}, nil
}

// Example_listener starts the two product ports and ops in the worked order,
// with a 308 from the HTTP port to the HTTPS one, and stops them.
func Example_listener() {
	dir, err := os.MkdirTemp("", "listener")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()
	ctx, stop := context.WithCancel(context.Background())
	app, err := startApp(ctx, appSettings{
		Routes:      http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hello") }),
		Logger:      slog.New(slog.DiscardHandler),
		HTTPSAddr:   "127.0.0.1:0",
		PlainAddr:   "127.0.0.1:0",
		OpsAddr:     "127.0.0.1:0",
		CertDir:     dir + "/keys",
		TrustBundle: dir + "/bundle.pem",
		FixedName:   "app.internal",
		PublicURLs:  []string{"https://app.example"},
		HSTSMaxAge:  365 * 24 * time.Hour,
	})
	if err != nil {
		fmt.Println("start:", err)
		stop()
		return
	}
	served := make(chan error, 1)
	go func() { served <- app.serve(ctx) }()
	fmt.Println("serving HTTPS on port", app.HTTPSPort)
	stop()
	fmt.Println("stopped:", <-served)
}
