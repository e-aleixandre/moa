package serve

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"html"
	"io"
	"net"
	"net/http"
	"regexp"
	"syscall"
)

// previewHTMLHoldLimit bounds what the injector holds back while waiting for
// an unfinished tag to close. Past it, bytes are forwarded as they are.
const previewHTMLHoldLimit = 64 << 10

// previewHTMLHeadLimit bounds how far past <head> meta CSP is looked for.
const previewHTMLHeadLimit = 512 << 10

var metaCSP = regexp.MustCompile(`(?is)<meta\b[^>]*\bhttp-equiv\s*=\s*(?:"content-security-policy"|'content-security-policy'|content-security-policy)[^>]*>`)
var headTag = regexp.MustCompile(`(?is)<head\b[^>]*>`)
var bodyOpenTag = regexp.MustCompile(`(?is)<body\b`)

const (
	htmlSeekingHead = iota
	htmlInHead
	htmlPassthrough
)

// htmlInjectReader adds the inspector right after <head> and strips meta CSP
// declarations from the head, while forwarding the document as it arrives.
// The only bytes it holds are an unfinished tag (from its last '<' with no
// '>' yet), so a tag the regexes look for is never split across two reads and
// a streamed page is never parked waiting for a buffer to fill.
type htmlInjectReader struct {
	src   io.Reader
	tag   []byte
	state int
	// headBytes counts what went through after <head>, to stop looking for
	// meta CSP in a document that never opens <body>.
	headBytes int
	pending   []byte
	out       []byte
	err       error
	scratch   [4096]byte
}

func newHTMLInjectReader(src io.Reader, parentOrigin string) *htmlInjectReader {
	return &htmlInjectReader{src: src, tag: []byte(`<script src="/__moa/inspector.js" data-moa-origin="` + html.EscapeString(parentOrigin) + `"></script>`)}
}

func (r *htmlInjectReader) Read(dst []byte) (int, error) {
	if len(dst) == 0 {
		return 0, nil
	}
	for {
		if len(r.out) > 0 {
			n := copy(dst, r.out)
			r.out = r.out[n:]
			return n, nil
		}
		if r.err != nil {
			if len(r.pending) > 0 || r.state == htmlSeekingHead {
				r.flush(true)
				if len(r.out) > 0 {
					continue
				}
			}
			return 0, r.err
		}
		n, err := r.src.Read(r.scratch[:])
		if n > 0 {
			if r.state == htmlPassthrough && len(r.pending) == 0 {
				r.out = append([]byte(nil), r.scratch[:n]...)
			} else {
				r.pending = append(r.pending, r.scratch[:n]...)
				r.flush(false)
			}
		}
		if err != nil {
			r.err = err
		}
		if n == 0 && err == nil {
			return 0, nil
		}
	}
}

func (r *htmlInjectReader) flush(final bool) {
	cut := len(r.pending)
	if !final && r.state != htmlPassthrough && cut < previewHTMLHoldLimit {
		if i := bytes.LastIndexByte(r.pending, '<'); i >= 0 && bytes.IndexByte(r.pending[i:], '>') < 0 {
			cut = i
		}
	}
	chunk := r.pending[:cut]
	r.pending = append([]byte(nil), r.pending[cut:]...)
	out := r.process(chunk)
	if final && r.state == htmlSeekingHead {
		// No <head> or <body> anywhere: a script at the end still runs.
		r.state = htmlPassthrough
		out = append(out, r.tag...)
	}
	r.out = append(r.out, out...)
}

func (r *htmlInjectReader) process(chunk []byte) []byte {
	switch r.state {
	case htmlSeekingHead:
		if bytes.Contains(chunk, []byte("/__moa/inspector.js")) {
			r.state = htmlPassthrough
			return chunk
		}
		head := headTag.FindIndex(chunk)
		body := bodyOpenTag.FindIndex(chunk)
		if head != nil && (body == nil || head[0] < body[0]) {
			r.state = htmlInHead
			out := append(append([]byte(nil), chunk[:head[1]]...), r.tag...)
			return append(out, r.process(chunk[head[1]:])...)
		}
		if body != nil {
			r.state = htmlPassthrough
			out := append(append([]byte(nil), chunk[:body[0]]...), r.tag...)
			return append(out, chunk[body[0]:]...)
		}
		return chunk
	case htmlInHead:
		// A meta after </head> is still parsed into the head, so stripping
		// runs until <body> (or a bounded amount of document without one).
		end := -1
		if loc := bodyOpenTag.FindIndex(chunk); loc != nil {
			end = loc[0]
		}
		r.headBytes += len(chunk)
		if end < 0 && r.headBytes <= previewHTMLHeadLimit {
			return metaCSP.ReplaceAll(chunk, nil)
		}
		if end < 0 {
			end = len(chunk)
		}
		r.state = htmlPassthrough
		out := metaCSP.ReplaceAll(chunk[:end], nil)
		return append(append([]byte(nil), out...), chunk[end:]...)
	default:
		return chunk
	}
}

// previewProblem is the page the iframe shows when the proxy cannot show the
// app. It names the address the user typed and the next step, nothing else.
type previewProblem struct {
	Title  string
	Detail string
}

func previewRevokedProblem() previewProblem {
	return previewProblem{
		Title:  "This device is no longer paired with moa",
		Detail: "Pair it again from moa on another device, then reopen Live Preview.",
	}
}

// previewUpstreamProblem turns a proxy failure into what the user can do.
func previewUpstreamProblem(err error, target *previewTarget) (previewProblem, int) {
	address := target.origin()
	var redirect *previewRedirectError
	var netErr net.Error
	var recordErr tls.RecordHeaderError
	var unknownAuthority x509.UnknownAuthorityError
	var hostnameErr x509.HostnameError
	var invalidCert x509.CertificateInvalidError
	var verifyErr *tls.CertificateVerificationError
	switch {
	case target.ctx.Err() != nil:
		return previewProblem{
			Title:  "This preview was closed",
			Detail: "It was replaced by a newer one or turned off. Reopen Live Preview in moa.",
		}, http.StatusGone
	case errors.As(err, &redirect):
		return previewProblem{
			Title:  "The app redirected outside the preview",
			Detail: "It tried to open " + redirect.origin + ", which Live Preview does not reach. Live Preview only opens addresses on this machine, its private network or the tailnet. Open the page in a new tab, or preview that address directly.",
		}, http.StatusBadGateway
	case errors.Is(err, syscall.ECONNREFUSED):
		return previewProblem{
			Title:  "Nothing is answering at " + address,
			Detail: "Start your dev server (for example npm run dev) and reload the preview. If it is running, check the port.",
		}, http.StatusBadGateway
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()):
		return previewProblem{
			Title:  address + " took too long to answer",
			Detail: "The dev server may be busy compiling or stuck. Wait a moment and reload the preview, or check its terminal.",
		}, http.StatusGatewayTimeout
	case errors.As(err, &recordErr):
		return previewProblem{
			Title:  address + " does not speak HTTPS",
			Detail: "Use the http:// address of your dev server instead.",
		}, http.StatusBadGateway
	case errors.As(err, &unknownAuthority) || errors.As(err, &hostnameErr) || errors.As(err, &invalidCert) || errors.As(err, &verifyErr):
		return previewProblem{
			Title:  "The certificate of " + address + " is not trusted",
			Detail: "Local HTTPS certificates are not accepted. Serve the app over http:// for the preview, or use a certificate this machine trusts.",
		}, http.StatusBadGateway
	default:
		return previewProblem{
			Title:  "Live Preview could not reach " + address,
			Detail: "Check that your dev server is running and reload the preview.",
		}, http.StatusBadGateway
	}
}

func writePreviewProblem(w http.ResponseWriter, status int, problem previewProblem) {
	h := w.Header()
	h.Del("Content-Length")
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>`+
		html.EscapeString(problem.Title)+`</title><style>body{font:16px/1.5 system-ui,-apple-system,sans-serif;margin:0;display:flex;min-height:100vh;align-items:center;justify-content:center;background:#fafafa;color:#1f1f1f}main{max-width:32rem;padding:24px}h1{font-size:18px;margin:0 0 8px}p{margin:0;color:#555}@media(prefers-color-scheme:dark){body{background:#151515;color:#eee}p{color:#aaa}}</style></head><body><main><h1>`+
		html.EscapeString(problem.Title)+`</h1><p>`+html.EscapeString(problem.Detail)+`</p></main></body></html>`)
}
