/* go-httplog - Apache-style access log.
   Copyright (C) 2025 Sergey Poznyakoff

   go-gdbm is free software; you can redistribute it and/or modify it
   under the terms of the GNU General Public License as published by the
   Free Software Foundation; either version 3 of the License, or (at your
   option) any later version.

   go-gdbm is distributed in the hope that it will be useful,
   but WITHOUT ANY WARRANTY; without even the implied warranty of
   MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
   GNU General Public License for more details.

   You should have received a copy of the GNU General Public License along
   with go-gdbm. If not, see <http://www.gnu.org/licenses/>. */

package httplog

import (
	"os"
	"io"
	"fmt"
	"net"
	"time"
	"bufio"
	"bytes"
	"slices"
	"strings"
	"net/http"
	"sync"
	"log"
	"github.com/lestrrat-go/strftime"
)

const (
	TextSegment = iota
	ConvSegment
)

// Supplies additional data for certain conversion specifiers.
type Metrics interface {
	// IP[:PORT] of the HTTP server
	//   %A, %p
	Listen() string

	// Handler name. Its semantics is up to the calling implementation.
	//   %R
	Handler() string

	// Remote logname (from identd, or the like).
	//   %l
	Ident() string

	// HTTP response status code.
	//   %s, %>s
	Status() int

	// The time taken to serve the request.
	//   %D, %T
	Duration() time.Duration

	// Size of response in bytes.
	//   %B, %b
	Size() int64
}

type segment interface {
	format(w io.Writer, r *http.Request, m Metrics)
}

type segmentText struct {
	text	string
}

func (s segmentText) format(w io.Writer, r *http.Request, m Metrics) {
	fmt.Fprint(w, s.text)
}

type segmentConv struct {
	form func(w io.Writer, r *http.Request, m Metrics)
}

func (s segmentConv) format(w io.Writer, r *http.Request, m Metrics) {
	s.form(w, r, m)
}

// HTTP Logger object.
type Logger struct {
	filename	*string
	output		io.WriteCloser
	mutex		sync.Mutex
	timeFmt		map[string]*strftime.Strftime
	endTime		time.Time
	segments	[]segment
	trustedNet	[]*net.IPNet
	// Name of the Forwarded header.
	ForwardedHeader	string
}

// Return a new HTTP logger.  Format is the log format to use.  Trustedlist is a list of IP addresses or CIDRs,
// that are considered trusted for the purpose of parsing the forwardedHeader (X-Forwarded-For or the like).
func NewWithForwardedHeader(format string, trustedlist []string, forwardedHeader string) *Logger {
	hl :=  &Logger{mutex: sync.Mutex{},
		timeFmt: make(map[string]*strftime.Strftime),
		ForwardedHeader: forwardedHeader,
	}
	hl.Parse(format)
	hl.trustedNet = []*net.IPNet{}
	for _, ips := range trustedlist {
		_, cidr, err := net.ParseCIDR(ips)
		if err != nil {
			if ip := net.ParseIP(ips); ip != nil {
				_, bits := ip.DefaultMask().Size()
				cidr = &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)}
			} else {
				log.Printf("can't parse %s: %v", ips, err)
				continue
			}
		}
		hl.trustedNet = append(hl.trustedNet, cidr)
	}
	return hl
}

// Default name of the ForwardedFor header.
const DefaultForwardedHeader = `X-Forwarded-For`

// Return a new HTTP logger.  Format is the log format to use.  Trustedlist is a list of IP addresses or CIDRs,
// that are considered trusted for the purpose of parsing the `X-Forwarded-For` header.
func New(format string, trustedlist []string) *Logger {
	return NewWithForwardedHeader(format, trustedlist, DefaultForwardedHeader)
}

func (hl *Logger) close() {
	if hl.output != nil && hl.output != os.Stdout {
		hl.output.Close()
	}
	hl.output = nil
}

// Close the logger.
func (hl *Logger) Close() {
	hl.mutex.Lock()
	defer hl.mutex.Unlock()
	hl.close()
}

type dummyCloser struct {
	io.Writer
}

func (c *dummyCloser) Close() error {
	return nil
}

// Set output channel for the logger.
func (hl *Logger) SetWriter(w io.Writer) {
	hl.mutex.Lock()
	defer hl.mutex.Unlock()
	hl.close()
	hl.output = &dummyCloser{w}
}

var (
	// This error is returned by the ReopenFile function, if no output filename is associated with
	// the logger.
	ErrNoFile = fmt.Errorf("not a file")
)

// If hl is a logger associated with a disk file, close the file and open it again.  This is intended for
// use after rotating the log file.
func (hl *Logger) ReopenFile() (err error) {
	hl.mutex.Lock()
	defer hl.mutex.Unlock()

	if hl.filename == nil {
		return ErrNoFile
	}
	hl.close()

	switch *hl.filename {
	case ``:
		hl.output = nil
	case `-`:
		hl.output = os.Stdout
	default:
		hl.output, err = os.OpenFile(*hl.filename, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0666)
	}
	return
}

// Associate the logger with the disk file and open it for output.
func (hl *Logger) OpenFile(name string) (err error) {
	hl.filename = &name
	return hl.ReopenFile()
}

// Parse the format string.
//
// Supported conversion specifiers:
//
//   %%            The percent sign.
//   %a            Client IP address of the request.  Determined using X-Forwarded-From, if available.
//   %{c}a         Underlying peer IP address of the connection.
//   %A            Local IP-address.  Uses Metrics.Listen().
//   %B            Size of response in bytes, excluding HTTP headers.  Uses Metrics.Size().
//   %b            Same as above, but in CLF format, i.e. a '-' rather than a 0 when no bytes are sent.
//   %D            The time taken to serve the request, in microseconds.
//   %{VAR}e       The contents of the environment variable VAR.
//   %h            Remote hostname.
//   %H            The request protocol.
//   %{FIELD}i     The contents of FIELD: header line in the request (only the first value in case of multiple headers).
//   %l            Remote logname, as returned by Metrics.Ident().
//   %m            The request method.
//   %p            The canonical port of the server serving the request, as reported by Metrics.Listen().
//   %q            The query string (prepended with a ? if a query string exists, otherwise an empty string).
//   %r            First line of request.
//   %R            Name of the handler generating the response, as returned by Metrics.Handler().
//   %s, %>s       Response status, as returned by Metrics.Status()
//   %t            Time the request was received, in the format [02/Jan/2016:15:04:05 -0700].
//   %{FORMAT}t    Time the request was received, in the form given by strftime(3) FORMAT.
//   %T            The time taken to serve the request, in seconds.  Reported by Metrics.Duration().
//   %{UNIT}T      The time taken to serve the request, in UNITs (ms, us, s).
//   %u            Remote user if the request was authenticated.  Supplied by r.URL.User.
//   %U            The URL path requested, not including any query string.
//   %v, %V        The canonical name of the server serving the request (given by r.Host).
func (hl *Logger) Parse(format string) {
	split := func(data []byte, atEOF bool) (advance int, token []byte, err error) {
		advance = 0
		n := bytes.IndexAny(data, "%\\")
		switch n {
		case 0:
			if data[0] == '%' {
				if data[1] == '{' {
					k := bytes.Index(data, []byte(`}`))
					if k == -1 {
						n = 2
					} else if k + 2 <= len(data) {
						n = k + 2
					} else {
						n = k + 1
					}
				} else if data[1] == '>' && data[2] == 's' {
					token = []byte{'%', 's',}
					advance = 3
				} else {
					n = 2
				}
			} else if len(data) > 1 { // data[0] == '\\'
				switch data[1] {
				case 'n':
					token = []byte{'\n'}
					advance = 2
				case 't':
					token = []byte{'\t'}
					advance = 2
				case '\\':
					token = []byte{'\\'}
					advance = 2
				default:
					n = 2
				}
			}

		case -1:
			n = len(data)
		}

		if advance == 0 {
			if n == 0 {
				token = nil
			} else {
				token = data[:n]
			}
			advance = n
		}
		if advance == len(data) {
			err = bufio.ErrFinalToken
		}
		return
	}

	scanner := bufio.NewScanner(strings.NewReader(format))
	scanner.Split(split)
	hl.segments = []segment{}
	for scanner.Scan() {
		tok := scanner.Bytes()
		if tok[0] == '%' {
			switch {
			case tok[1] == '%':
				hl.addText(`%`)
			case tok[1] == '{' && len(tok) == 2:
				hl.addText(string(tok))
			case tok[1] == '{':
				hl.addFormat(tok[len(tok)-1], string(tok[2:len(tok)-2]))
			default:
				hl.addFormat(tok[1], "")
			}
		} else {
			hl.addText(string(tok))
		}
	}
}

// Log the request r.  The metrics supplies information about request handling.  Time marks the end of the request
// processing.
func (hl *Logger) LogAtTime(r *http.Request, m Metrics, t time.Time) {
	hl.mutex.Lock()
	defer hl.mutex.Unlock()
	hl.endTime = t
	if hl.output == nil || len(hl.segments) == 0 {
		return
	}
	for _, s := range hl.segments {
		s.format(hl.output, r, m)
	}
	fmt.Fprintln(hl.output)
}

// Log the request r.  The metrics supplies information about request handling.  Mark the entry with the current
// timestamp.
func (hl *Logger) Log(r *http.Request, m Metrics) {
	hl.LogAtTime(r, m, time.Now())
}

func (hl *Logger) addText(text string) {
	segm := segmentText{text: text}
	hl.segments = append(hl.segments, segm)
}

func (hl *Logger) isTrustedIP(ips string) bool {
	if hl.trustedNet != nil {
		ip := net.ParseIP(ips)
		if ip != nil {
			for _, ipnet := range hl.trustedNet {
				if ipnet.Contains(ip) {
					return true
				}
			}
		}
	}
	return false
}

// Return remote IP address, obtained from the ForwardedHeader value.
func (hl *Logger) GetRemoteIP(r *http.Request) string {
	remoteip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remoteip = r.RemoteAddr
	}
	if err == nil && hl.isTrustedIP(remoteip) {
		xff := r.Header.Get(hl.ForwardedHeader)
		if xff != "" {
			iplist := strings.Split(xff, ",")
			slices.Reverse(iplist)
			for _, ip := range iplist {
				ip = strings.TrimSpace(ip)
				if ! hl.isTrustedIP(ip) {
					return ip
				}
			}
		}
	}
	return remoteip
}

func (hl *Logger) addFormat(c byte, q string) {
	segm := segmentConv{}
	switch c {
	case 'a':
		if q == "c" {
			segm.form = func(w io.Writer, r *http.Request, m Metrics) {
				ip, _, err := net.SplitHostPort(r.RemoteAddr)
				if err != nil {
					ip = r.RemoteAddr
				}
				fmt.Fprint(w, ip)
			}
		} else {
			segm.form = func(w io.Writer, r *http.Request, m Metrics) {
				fmt.Fprint(w, hl.GetRemoteIP(r))
			}
		}

	case 'A':
		segm.form = func(w io.Writer, r *http.Request, m Metrics) {
			if m != nil {
				ip, _, err := net.SplitHostPort(m.Listen())
				if err != nil {
					ip = "0.0.0.0"
				}
				fmt.Fprint(w, ip)
			} else {
				fmt.Fprint(w, `-`)
			}
		}

	case 'B':
		segm.form = func(w io.Writer, r *http.Request, m Metrics) {
			if m != nil {
				fmt.Fprint(w, m.Size())
			} else {
				fmt.Fprint(w, `-`)
			}
		}

	case 'b':
		segm.form = func(w io.Writer, r *http.Request, m Metrics) {
			if m != nil {
				if size := m.Size(); size == 0 {
					fmt.Fprint(w, "-")
				} else {
					fmt.Fprint(w, size)
				}
			} else {
				fmt.Fprint(w, `-`)
			}
		}

	case 'D':
		segm.form = func(w io.Writer, r *http.Request, m Metrics) {
			if m != nil {
				fmt.Fprint(w, m.Duration().Microseconds())
			} else {
				fmt.Fprint(w, `-`)
			}
		}

	case 'e':
		segm.form = func(w io.Writer, r *http.Request, m Metrics) {
			fmt.Fprint(w, os.Getenv(q))
		}

	case 'h':
		segm.form = func(w io.Writer, r *http.Request, m Metrics) {
			fmt.Fprint(w, r.RemoteAddr)
		}

	case 'H':
		segm.form = func(w io.Writer, r *http.Request, m Metrics) {
			fmt.Fprint(w, r.Proto)
		}

	case 'i':
		segm.form = func(w io.Writer, r *http.Request, m Metrics) {
			fmt.Fprint(w, r.Header.Get(http.CanonicalHeaderKey(q)))
		}

	case 'l':
		segm.form = func(w io.Writer, r *http.Request, m Metrics) {
			if m != nil {
				if s := m.Ident(); s != `` {
					fmt.Fprint(w, s)
					return
				}
			}
			fmt.Fprint(w, "-")
		}

	case 'm':
		segm.form = func(w io.Writer, r *http.Request, m Metrics) {
			fmt.Fprint(w, r.Method)
		}

	case 'p':
		segm.form = func(w io.Writer, r *http.Request, m Metrics) {
			if m != nil {
				_, port, err := net.SplitHostPort(m.Listen())
				if err != nil {
					if r.TLS != nil {
						port = "443"
					} else {
						port = "80"
					}
				}
				fmt.Fprint(w, port)
			} else {
				fmt.Fprint(w, `-`)
			}
		}

	case 'q':
		segm.form = func(w io.Writer, r *http.Request, m Metrics) {
			if r.URL.RawQuery != "" {
				fmt.Fprintf(w, "?%s", r.URL.RawQuery)
			}
		}

	case 'r':
		segm.form = func(w io.Writer, r *http.Request, m Metrics) {
			fmt.Fprint(w, r.Method, " ", r.RequestURI, " ", r.Proto)
		}

	case 'R':
		segm.form = func(w io.Writer, r *http.Request, m Metrics) {
			if m != nil {
				if s := m.Handler(); s != `` {
					fmt.Fprint(w, s)
					return
				}
			}
			fmt.Fprint(w, "-")
		}

	case 's':
		segm.form = func(w io.Writer, r *http.Request, m Metrics) {
			if m != nil {
				fmt.Fprint(w, m.Status())
			} else {
				fmt.Fprint(w, `-`)
			}
		}

	case 't':
		segm.form = func(w io.Writer, r *http.Request, m Metrics) {
			t := hl.endTime
			qs := q
			if strings.HasPrefix(qs, "begin:") {
				qs  = strings.TrimPrefix(qs, "begin:")
				if m != nil {
					t = t.Add(- m.Duration())
				}
			} else if strings.HasPrefix(qs, "end:") {
				qs  = strings.TrimPrefix(qs, "end:")
			} else if m != nil {
				t = t.Add(- m.Duration())
			}

			switch qs {
			case "":
				fmt.Fprint(w, t.Format("[02/Jan/2006 15:04:05 -0700]"))
			case "s","sec":
				fmt.Fprint(w, t.Unix())

			case "ms","msec":
				fmt.Fprint(w, t.UnixMicro())

			case "us","usec":
				fmt.Fprint(w, t.UnixMilli())

			case "msec_frac":
				fmt.Fprintf(w, "%f", float64(t.UnixNano())/1e3)

			case "usec_frac":
				fmt.Fprintf(w, "%f", float64(t.UnixNano())/1e6)

			default:
				sft, ok := hl.timeFmt[q]
				if ! ok {
					var err error
					sft, err = strftime.New(q)
					if err != nil {
						log.Printf("%s: %v", q, err)
						sft, err = strftime.New("%c")
						if err != nil {
							log.Fatalf("can't use %%{%%s}T nor %%{%%c}T in logs; last error: %v", err)
						}
					}
					hl.timeFmt[q] = sft
				}
				sft.Format(w, t)
			}
		}

	case 'T':
		switch q {
		case `ms`:
			segm.form = func(w io.Writer, r *http.Request, m Metrics) {
				if m != nil {
					fmt.Fprint(w, m.Duration().Microseconds())
				} else {
					fmt.Fprint(w, `-`)
				}
			}
		case `us`:
			segm.form = func(w io.Writer, r *http.Request, m Metrics) {
				if m != nil {
					fmt.Fprint(w, m.Duration().Milliseconds())
				} else {
					fmt.Fprint(w, `-`)
				}
			}
		case `s`,``:
			segm.form = func(w io.Writer, r *http.Request, m Metrics) {
				if m != nil {
					fmt.Fprint(w, m.Duration().Seconds())
				} else {
					fmt.Fprint(w, `-`)
				}
			}
		}

	case 'u':
		segm.form = func(w io.Writer, r *http.Request, m Metrics) {
			var s string
			if r.URL.User != nil {
				s = r.URL.User.Username()
			}
			if s == `` {
				s = `-`
			}
			fmt.Fprint(w, s)
		}

	case 'U':
		segm.form = func(w io.Writer, r *http.Request, m Metrics) {
			fmt.Fprint(w, r.URL.Path)
		}

	case 'v', 'V':
		segm.form = func(w io.Writer, r *http.Request, m Metrics) {
			if host, _, err := net.SplitHostPort(r.Host); err == nil {
				fmt.Fprint(w, host)
			} else {
				fmt.Fprint(w, r.Host)
			}
		}

	default:
		segm.form = func(w io.Writer, r *http.Request, m Metrics) {
			fmt.Fprint(w, "%")
			if q != "" {
				fmt.Fprintf(w, "{%s}", q)
			}
			fmt.Fprintf(w, "%c", c)
		}
	}
	hl.segments = append(hl.segments, segm)
}
