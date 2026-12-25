package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/snclabs/plant-flow/internal/api"
	"github.com/snclabs/plant-flow/internal/demo"
	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/layout"
)

// config returns the settings of the database a server runs on.
func config(f flags) (*engine.Config, error) {
	cfg := engine.NewConfig()
	if f.has("data") {
		// An empty name would silently mean a database in memory.
		if f.get("data") == "" {
			return nil, usagef("option --data needs a directory")
		}
		cfg.Dir = f.get("data")
	}
	if f.has("policy") {
		policy, err := layout.ParsePolicy(f.get("policy"))
		if err != nil {
			return nil, usagef("%s", err.Error())
		}
		cfg.Policy = policy
	}
	var err error
	if cfg.BlockNodes, err = f.integer("block-nodes", cfg.BlockNodes); err != nil {
		return nil, err
	}
	if cfg.Retention, err = f.integer("retention", cfg.Retention); err != nil {
		return nil, err
	}
	// A checkpoint bounds what a restart has to replay, by count and by size.
	cfg.CheckpointEveryRecords = 5000
	cfg.CheckpointEveryBytes = 256 * 1024 * 1024
	// Settings no database can be opened with are a mistake on the command line; they are
	// refused before anything is created.
	if err := cfg.Validate(); err != nil {
		return nil, usagef("%s", err.Error())
	}
	return cfg, nil
}

// createPrivate creates the data directory for its owner only; an existing one is left as it
// is. (On Windows the mode means nothing: access is governed by the lists of the directory
// it is created in.)
func createPrivate(dir string) error {
	if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
		return nil
	}
	return os.MkdirAll(dir, 0o700)
}

// loopbackBind reports whether host, the host of an address to listen on, is the name
// localhost or a loopback address. It is the rule of the server (api.New), asked here first so
// that the refusal comes before anything is opened.
func loopbackBind(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// loopbackBound reports whether addr, the address a listener was bound to, is a loopback
// address.
func loopbackBound(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if zone := strings.IndexByte(host, '%'); zone >= 0 {
		host = host[:zone]
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// serve opens the database, starts the server and waits for the request to stop.
func (p *program) serve(f flags) (int, error) {
	if err := f.known("data", "bind", "port", "tokens", "insecure-no-auth", "policy", "block-nodes", "retention", "demo", "tls-cert", "tls-key"); err != nil {
		return 0, err
	}
	bind := "127.0.0.1"
	if f.has("bind") {
		bind = f.get("bind")
	}
	// An IPv6 address may be given with or without its brackets.
	host := bind
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if host == "" {
		// Without a host the listener would take every address of the machine.
		return 0, usagef("option --bind needs an address")
	}
	port, err := f.integer("port", 7420)
	if err != nil {
		return 0, err
	}
	if port < 0 || port > 65535 {
		return 0, usagef("option --port needs a number from 0 to 65535")
	}
	if f.has("tls-cert") != f.has("tls-key") {
		return 0, usagef("give --tls-cert and --tls-key together, or neither")
	}
	secure := f.has("tls-cert")
	if secure && (f.get("tls-cert") == "" || f.get("tls-key") == "") {
		// Empty names would silently mean a server without TLS.
		return 0, usagef("options --tls-cert and --tls-key need a file each")
	}
	var auth *api.Auth
	switch {
	case f.has("tokens"):
		if auth, err = api.FromFile(f.get("tokens")); err != nil {
			return 0, err
		}
	case f.has("insecure-no-auth"):
		if !loopbackBind(host) {
			return 0, usagef("--insecure-no-auth is only allowed on a loopback address")
		}
		auth = api.Insecure()
	default:
		return 0, usagef("serve needs --tokens FILE (or --insecure-no-auth on loopback)")
	}
	cfg, err := config(f)
	if err != nil {
		return 0, err
	}
	if cfg.Dir != "" {
		if err := createPrivate(cfg.Dir); err != nil {
			return 0, err
		}
	}
	// From here on a request to stop is answered by closing what was opened: it must not end
	// the process while the server is being started.
	stop, release := p.signals()
	defer release()
	db, err := engine.Open(cfg)
	if err != nil {
		return 0, err
	}
	var audit *api.AuditLog
	srv, err := func() (*api.Server, error) {
		if f.has("demo") && db.Current().Layout.N == 0 {
			if err := demo.Load(db, p.now()); err != nil {
				return nil, err
			}
		}
		trail := "" // in memory, like the data
		if cfg.Dir != "" {
			trail = filepath.Join(cfg.Dir, "audit.log")
		}
		var err error
		if audit, err = api.NewAuditLog(trail); err != nil {
			return nil, err
		}
		srv, err := api.New(db, auth, audit, api.Options{
			Addr:        net.JoinHostPort(host, strconv.Itoa(port)),
			Workers:     max(4, runtime.NumCPU()),
			TLSCertFile: f.get("tls-cert"),
			TLSKeyFile:  f.get("tls-key"),
		})
		if err != nil {
			return nil, err
		}
		if err := srv.Start(); err != nil {
			return nil, err
		}
		return srv, nil
	}()
	if err != nil {
		// Do not leave the data directory locked behind a server that never started.
		_ = db.Close()
		if audit != nil {
			_ = audit.Close()
		}
		return 0, err
	}
	// The first line names the port that was bound: with --port 0 it is how a caller learns it.
	line := "plantflow " + version + " listening on " + bind + ":" + strconv.Itoa(srv.Port())
	if auth.IsOpen() {
		line += " (no authentication)"
	}
	if cfg.Dir == "" {
		line += ", data in memory"
	} else {
		line += ", data " + cfg.Dir
	}
	line += ", snapshot " + db.Current().Token.Snapshot()
	if secure {
		line += ", TLS"
	}
	fmt.Fprintln(p.stdout, line)
	if !secure && !loopbackBound(srv.Addr()) {
		fmt.Fprintln(p.stderr, "plantflow: listening on "+bind+" over plain HTTP; tokens and data cross the network unencrypted unless a TLS-terminating proxy is in front (or the server is given --tls-cert and --tls-key)")
	}
	<-stop
	// The server first, so that no request is cut off by the database closing under it; the
	// audit trail last, so that it holds the requests that were still answered.
	code := exitOK
	for _, shut := range []func() error{srv.Close, db.Close, audit.Close} {
		if err := shut(); err != nil {
			fmt.Fprintln(p.stderr, "plantflow: "+describe(err))
			code = exitFailure
		}
	}
	return code, nil
}
