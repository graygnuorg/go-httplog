package httplog

import (
	"bytes"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

type TestMetrics struct {
	address		string
	ident		string
	handler		string
	status		int
	duration	time.Duration
	size		int64
}

func (m *TestMetrics) Listen() string {
	return m.address
}

func (m *TestMetrics) Ident() string {
	return m.ident
}

func (m *TestMetrics) Handler() string {
	return m.handler
}

func (m *TestMetrics) Status() int {
	return m.status
}

func (m *TestMetrics) Duration() time.Duration {
	return m.duration
}

func (m *TestMetrics) Size() int64 {
	return m.size
}

func runlogWithTrustedIPs(format string, trustedlist []string, r *http.Request, m Metrics) string {
	hl := New(format, trustedlist)
	var buf bytes.Buffer
	hl.SetWriter(&buf)
	hl.LogAtTime(r, m, time.Date(2025, 11, 6, 18, 15, 21, 543210250, time.FixedZone("UTC+2", 2*60*60)))
	return strings.TrimSuffix(buf.String(), "\n")
}

func runlog(format string, r *http.Request, m Metrics) string {
	if r == nil {
		r = newRequest(http.MethodGet, "/", "192.0.2.1:8080", nil)
	}
	return runlogWithTrustedIPs(format, nil, r, m)
}

func expect(t *testing.T, got, exp string) {
	if exp != got {
		t.Fatalf("Unexpected output: '%s'", got)
	}
}

func newRequest(method, uri, addr string, hdr []string) *http.Request {
	url := &url.URL{}
	url.Path, url.RawQuery, _ = strings.Cut(uri, "?")
	header := make(http.Header, len(hdr))
	for _, s := range hdr {
		f, v, _ := strings.Cut(s, `:`)
		header[f] = []string{strings.TrimLeft(v, " \t")}
	}
	return &http.Request{
		Method: method,
		URL: url,
		Proto: "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header: header,
		Host: "example.org",
		RemoteAddr: addr,
		RequestURI: uri,
	}
}

func TestText(t *testing.T) {
	format := "word"
	expect(t, runlog(format, &http.Request{}, nil), format)
}

func TestConv_percent(t *testing.T) {
	expect(t, runlog(`%%`, &http.Request{}, nil), `%`)
}

func TestConv_a(t *testing.T) {
	expect(t, runlog("%a", nil, nil), "192.0.2.1")
	req := newRequest(http.MethodGet, "/", "127.0.0.1", []string{`X-Forwarded-For: 192.0.2.5, 192.0.2.1, 127.0.0.1`})
	expect(t, runlog("%a", req, nil), "127.0.0.1")
//	expect(t, runlogWithTrustedIPs("%a", []string{"192.0.2.15", "192.0.2.1", "127.0.0.0/8"}, req, nil), "192.0.2.5")
//	expect(t, runlogWithTrustedIPs("%a", []string{"192.0.2.15", "127.0.0.0/8"}, req, nil), "192.0.2.1")
}

func TestConv_ca(t *testing.T) {
	expect(t, runlog("%{c}a", nil, nil), "192.0.2.1")
	expect(t, runlogWithTrustedIPs("%{c}a",
		[]string{"192.0.2.15", "192.0.2.1", "127.0.0.0/8"},
		newRequest(http.MethodGet, "/", "127.0.0.1", []string{`X-Forwarded-For: 192.0.2.5, 192.0.2.1, 127.0.0.1`}), nil),
		"127.0.0.1")
}

func TestConv_A(t *testing.T) {
	expect(t, runlog("%A", nil, nil), "-")
	expect(t, runlog("%A", nil, &TestMetrics{address: "192.0.2.5:8081",}), "192.0.2.5")
}

func TestConv_B(t *testing.T) {
	expect(t, runlog("%B", nil, nil), "-")
	expect(t, runlog("%B", nil, &TestMetrics{size: 1500,}), "1500")
	expect(t, runlog("%B", nil, &TestMetrics{size: 0,}), "0")
}

func TestConv_b(t *testing.T) {
	expect(t, runlog("%b", nil, nil), "-")
	expect(t, runlog("%b", nil, &TestMetrics{size: 1500,}), "1500")
	expect(t, runlog("%b", nil, &TestMetrics{size: 0,}), "-")
}

func TestConv_D(t *testing.T) {
	expect(t, runlog("%D",
		nil, &TestMetrics{duration: time.Duration(50021),}),
		"50")
}

func TestConv_e(t *testing.T) {
	if err := os.Setenv("HTTPLOG_TEST", "TestConv_D"); err != nil {
		t.Error("can't setenv:", err)
		return
	}
	expect(t, runlog("%{HTTPLOG_TEST}e", nil, nil), "TestConv_D")
}

func TestConv_h(t *testing.T) {
	expect(t, runlog("%h", nil, nil), "192.0.2.1:8080")
}

func TestConv_H(t *testing.T) {
	expect(t, runlog("%H", nil, nil), "HTTP/1.1")
}

func TestConv_i(t *testing.T) {
	expect(t, runlog("%{Referer}i", newRequest(http.MethodGet, "/", "192.0.2.1:8080", []string{`Referer: TestConv_i`,}), nil),
		"TestConv_i")
}

func TestConv_l(t *testing.T) {
	expect(t, runlog("%l", nil, nil), "-")
	expect(t, runlog("%l", nil, &TestMetrics{}), "-")
	expect(t, runlog("%l", nil, &TestMetrics{ident: `ruser`}), "ruser")
}

func TestConv_m(t *testing.T) {
	expect(t, runlog("%m", nil, nil), http.MethodGet)
}

func TestConv_p(t *testing.T) {
	expect(t, runlog("%p", nil, nil), "-")
	expect(t, runlog("%p", nil, &TestMetrics{address: `127.0.0.4:8081`,}), "8081")
	expect(t, runlog("%p", nil, &TestMetrics{address: `127.0.0.4`,}), "80")
}

func TestConv_q(t *testing.T) {
	expect(t, runlog("%q", nil, nil), "")
	expect(t, runlog("%q", newRequest(http.MethodGet, "/?foo=bar", "192.0.2.1:8080", nil), nil), "?foo=bar")
}

func TestConv_r(t *testing.T) {
	expect(t, runlog("%r", newRequest(http.MethodGet, "/access?foo=bar", "192.0.2.1:8080", nil), nil),
		"GET /access?foo=bar HTTP/1.1")
}

func TestConv_R(t *testing.T) {
	expect(t, runlog("%R", nil, &TestMetrics{handler: "TestConv_R",}), "TestConv_R")
}

func TestConv_s(t *testing.T) {
	expect(t, runlog("%s", nil, &TestMetrics{status: 201,}), "201")
	expect(t, runlog("%>s", nil, &TestMetrics{status: 201,}), "201")
}

func TestConv_t(t *testing.T) {
	expect(t, runlog("%t", nil, nil),		"[06/Nov/2025 18:15:21 +0200]")
	expect(t, runlog("%{sec}t", nil, nil),		"1762445721")
	expect(t, runlog("%{msec}t", nil, nil),		"1762445721543210")
	expect(t, runlog("%{usec}t", nil, nil),		"1762445721543")
	// expect(t, runlog("%{msec_frac}t", nil, nil),	"1762445721543210.250")
	// expect(t, runlog("%{usec_frac}t", nil, nil),	"1762445721543.210")
	expect(t, runlog("%{%Y-%m-%d %H:%M:%S}t", nil, nil),					"2025-11-06 18:15:21")
	expect(t, runlog("%{sec}t", nil, &TestMetrics{duration: 5*time.Second,}),		"1762445716")
	expect(t, runlog("%{begin:sec}t", nil, &TestMetrics{duration: 5*time.Second,}),		"1762445716")
	expect(t, runlog("%{end:sec}t", nil, nil),						"1762445721")
	expect(t, runlog("%{end:sec}t", nil, &TestMetrics{duration: 5*time.Second,}),		"1762445721")
}

func TestConv_T(t *testing.T) {
	expect(t, runlog("%T", nil, nil), "-")
	expect(t, runlog("%T", nil,	&TestMetrics{duration: 543210*time.Microsecond,}),	"0.54321")
	expect(t, runlog("%{s}T", nil,	&TestMetrics{duration: 543210*time.Microsecond,}),	"0.54321")
	expect(t, runlog("%{ms}T", nil,	&TestMetrics{duration: 543210*time.Microsecond,}),	"543210")
	expect(t, runlog("%{us}T", nil, &TestMetrics{duration: 543210*time.Microsecond,}),	"543")
}

func TestConv_u(t *testing.T) {
	req := newRequest(http.MethodGet, "/", "192.0.2.1:8080", nil)
	expect(t, runlog("%u", req, nil), "-")
	req.URL.User = url.User("gray")
	expect(t, runlog("%u", req, nil), "gray")
}

func TestConv_U(t *testing.T) {
	req := newRequest(http.MethodGet, "/foo/bar/baz?q=11", "192.0.2.1:8080", nil)
	expect(t, runlog("%U", req, nil), "/foo/bar/baz")
}

func TestConv_v(t *testing.T) {
	expect(t, runlog("%v", nil, nil), "example.org")
}

func TestConv_invalid(t *testing.T) {
	expect(t, runlog("%G", nil, nil), "%G")
	expect(t, runlog("%{foo}G", nil, nil), "%{foo}G")
}

func TestConv_escape(t *testing.T) {
	expect(t, runlog(`a\nb\tc\\d\efgh`, nil, nil), "a\nb\tc\\d\\efgh")
}

func TestConvComplex(t *testing.T) {
	req := newRequest(http.MethodGet, "/view?ascii=true", "192.0.2.1:8080",
		[]string{`Referer: http://foo.bar`, `User-Agent: httplog_test`})
	metrics := &TestMetrics{
		address: `192.0.2.5:8081`,
		status: 200,
		size: 47,
	}
	expect(t, runlog(`%v:%p %l %u %t "%r" %>s %b "%{Referer}i" "%{User-agent}i"`, req, metrics),
		`example.org:8081 - - [06/Nov/2025 18:15:21 +0200] "GET /view?ascii=true HTTP/1.1" 200 47 "http://foo.bar" "httplog_test"`)
}



