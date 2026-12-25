package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// hostPort is a host name, an IPv4 address or a bracketed IPv6 address, then a port. Nothing
// else.
var hostPort = regexp.MustCompile(`\A([A-Za-z0-9.-]+|\[[0-9A-Fa-f:]+\]):[0-9]{1,5}\z`)

// The time limits of the query client.
const (
	connectTimeout = 10 * time.Second
	requestTimeout = 600 * time.Second
)

// query sends statements to a server and prints the answer. The exit status is 0 only when
// the server answered with status 200.
func (p *program) query(f flags, rest []string) (int, error) {
	if err := f.known("addr", "token", "token-file", "params", "params-file", "tls", "ca-file"); err != nil {
		return 0, err
	}
	if !f.has("addr") || len(rest) != 1 {
		return 0, usagef("query needs --addr HOST:PORT and one quoted statement text")
	}
	// Only a host and a port: anything else would let the address choose the route.
	addr := f.get("addr")
	if !hostPort.MatchString(addr) {
		return 0, usagef("--addr must be HOST:PORT")
	}
	colon := strings.LastIndexByte(addr, ':')
	host := addr[:colon]
	if n, err := strconv.Atoi(addr[colon+1:]); err != nil || n > 65535 {
		return 0, usagef("--addr must be HOST:PORT")
	}
	secure := f.has("tls")
	if f.has("ca-file") && !secure {
		// Without this the request would go out unencrypted although a CA was named.
		return 0, usagef("--ca-file needs --tls")
	}
	if f.has("params") && f.has("params-file") {
		return 0, usagef("give --params or --params-file, not both")
	}
	body := struct {
		Q      string          `json:"q"`
		Params json.RawMessage `json:"params,omitempty"`
	}{Q: rest[0]}
	if f.has("params") || f.has("params-file") {
		option, text := "--params", []byte(f.get("params"))
		if f.has("params-file") {
			option = "--params-file"
			var err error
			if text, err = os.ReadFile(f.get("params-file")); err != nil {
				return 0, err
			}
		}
		params, err := jsonObject(text)
		if err != nil {
			return 0, usagef("%s is not a JSON object: %s", option, err.Error())
		}
		body.Params = params
	}
	// A token on the command line shows up in the process list and the shell history; a file or
	// the environment does not.
	token := f.get("token")
	if f.has("token-file") {
		text, err := os.ReadFile(f.get("token-file"))
		if err != nil {
			return 0, err
		}
		token = strings.TrimSpace(string(text))
	} else if !f.has("token") {
		token = p.env("PLANTFLOW_TOKEN")
	}
	if strings.ContainsFunc(token, func(r rune) bool { return r < 0x21 || r > 0x7e }) {
		// Such a token could not be sent in an Authorization header. The message does not
		// show it.
		return 0, usagef("the token must consist of visible ASCII characters without spaces")
	}
	var sent bytes.Buffer
	enc := json.NewEncoder(&sent)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(body); err != nil {
		return 0, err
	}
	scheme := "http"
	transport := &http.Transport{
		// The request goes to the address that was given, not through a proxy named by the
		// environment.
		Proxy:               nil,
		DialContext:         (&net.Dialer{Timeout: connectTimeout}).DialContext,
		TLSHandshakeTimeout: connectTimeout,
		DisableKeepAlives:   true,
	}
	if secure {
		scheme = "https"
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		if f.has("ca-file") {
			pool, err := certificatePool(f.get("ca-file"))
			if err != nil {
				return 0, err
			}
			transport.TLSClientConfig.RootCAs = pool
		}
	}
	req, err := http.NewRequest(http.MethodPost, scheme+"://"+addr+"/v1/query", bytes.NewReader(bytes.TrimSuffix(sent.Bytes(), []byte("\n"))))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		if !secure && !loopbackHost(host) {
			fmt.Fprintln(p.stderr, "plantflow: sending the token to "+host+" over plain HTTP")
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   requestTimeout,
		// The answer of the address that was asked is the answer; a redirect is not followed,
		// least of all with the token.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, unreachable(err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, unreachable(err)
	}
	fmt.Fprintln(p.stdout, string(answer))
	if resp.StatusCode != http.StatusOK {
		return exitFailure, nil
	}
	return exitOK, nil
}

// jsonObject returns text as the JSON object it must be, or the reason why it is not one.
func jsonObject(text []byte) (json.RawMessage, error) {
	var raw json.RawMessage
	if err := json.Unmarshal(text, &raw); err != nil {
		return nil, err
	}
	if raw = bytes.TrimSpace(raw); len(raw) == 0 || raw[0] != '{' {
		return nil, errors.New("the value is not an object")
	}
	return raw, nil
}

// certificatePool reads the certificates of a PEM file: the only authorities the client then
// trusts.
func certificatePool(file string) (*x509.CertPool, error) {
	text, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(text) {
		return nil, fmt.Errorf("%s: no certificate in PEM form found", file)
	}
	return pool, nil
}

// loopbackHost reports whether host, as it stands in --addr, is a loopback address or a name
// that stands for loopback addresses only. A name that cannot be resolved is not.
func loopbackHost(host string) bool {
	name := strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if ip := net.ParseIP(name); ip != nil {
		return ip.IsLoopback()
	}
	ctx, cancel := context.WithTimeout(context.Background(), connectTimeout)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, name)
	if err != nil || len(addrs) == 0 {
		return false
	}
	for _, a := range addrs {
		if !a.IP.IsLoopback() {
			return false
		}
	}
	return true
}

// unreachable puts an error of the request into the words of the command line: a connection
// that could not be made, or an answer that did not come in time, is "cannot reach the
// server"; anything else is said as it is, without the address that every such error of the
// standard library starts with.
func unreachable(err error) error {
	cause := err
	var ue *url.Error
	if errors.As(err, &ue) {
		cause = ue.Err
	}
	var op *net.OpError
	var timeout interface{ Timeout() bool }
	if (errors.As(err, &op) && op.Op == "dial") || (errors.As(err, &timeout) && timeout.Timeout()) {
		return errors.New("cannot reach the server: " + cause.Error())
	}
	return cause
}
