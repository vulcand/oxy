/*
Package buffer provides http.Handler middleware that solves several problems when dealing with http requests:

Reads the entire request and response into buffer, optionally buffering it to disk for large requests.
Checks the limits for the requests and responses, rejecting in case if the limit was exceeded.
Changes request content-transfer-encoding from chunked and provides total size to the handlers.

Examples of a buffering middleware:

	// sample HTTP handler.
	handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
	  w.Write([]byte("hello"))
	})

	// Buffer will read the body in buffer before passing the request to the handler
	// calculate total size of the request and transform it from chunked encoding
	// before passing to the server
	buffer.New(handler)

	// This version will buffer up to 2MB in memory and will serialize any extra
	// to a temporary file, if the request size exceeds 10MB it will reject the request
	buffer.New(handler,
	  buffer.MemRequestBodyBytes(2 * 1024 * 1024),
	  buffer.MaxRequestBodyBytes(10 * 1024 * 1024))

	// Will do the same as above, but with responses
	buffer.New(handler,
	  buffer.MemResponseBodyBytes(2 * 1024 * 1024),
	  buffer.MaxResponseBodyBytes(10 * 1024 * 1024))

	// Buffer will replay the request if the handler returns error at least 3 times
	// before returning the response
	buffer.New(handler, buffer.Retry(`IsNetworkError() && Attempts() <= 2`))
*/
package buffer

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"reflect"
	"syscall"

	"github.com/vulcand/oxy/v2/internal/multibuf"
	"github.com/vulcand/oxy/v2/utils"
)

const (
	// DefaultMemBodyBytes Store up to 1MB in RAM.
	DefaultMemBodyBytes = 1048576
	// DefaultMaxBodyBytes No limit by default.
	DefaultMaxBodyBytes = -1
	// DefaultMaxRetryAttempts Maximum retry attempts.
	DefaultMaxRetryAttempts = 10
)

var errHandler utils.ErrorHandler = &SizeErrHandler{}

// Buffer is responsible for buffering requests and responses
// It buffers large requests and responses to disk.
type Buffer struct {
	disableRequest      bool
	maxRequestBodyBytes int64
	memRequestBodyBytes int64

	disableResponse      bool
	maxResponseBodyBytes int64
	memResponseBodyBytes int64

	defaultStatusCode int

	retryPredicate hpredicate

	tempDir string

	next       http.Handler
	errHandler utils.ErrorHandler

	verbose bool
	log     utils.Logger
}

// New returns a new buffer middleware. New() function supports optional functional arguments.
func New(next http.Handler, setters ...Option) (*Buffer, error) {
	strm := &Buffer{
		next: next,

		maxRequestBodyBytes: DefaultMaxBodyBytes,
		memRequestBodyBytes: DefaultMemBodyBytes,

		maxResponseBodyBytes: DefaultMaxBodyBytes,
		memResponseBodyBytes: DefaultMemBodyBytes,

		defaultStatusCode: http.StatusOK,

		log: &utils.NoopLogger{},
	}

	for _, s := range setters {
		if err := s(strm); err != nil {
			return nil, err
		}
	}

	if strm.errHandler == nil {
		strm.errHandler = errHandler
	}

	return strm, nil
}

// Wrap sets the next handler to be called by buffer handler.
func (b *Buffer) Wrap(next http.Handler) error {
	b.next = next
	return nil
}

func (b *Buffer) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if b.disableRequest && b.disableResponse {
		b.next.ServeHTTP(w, req)

		return
	}

	if b.verbose {
		dump := utils.DumpHTTPRequest(req)

		b.log.Debug("vulcand/oxy/buffer: begin ServeHttp on request: %s", dump)
		defer b.log.Debug("vulcand/oxy/buffer: completed ServeHttp on request: %s", dump)
	}

	var body multibuf.MultiReader

	var totalSize int64

	outReq := req

	if !b.disableRequest {
		if err := b.checkLimit(req); err != nil {
			b.log.Error("vulcand/oxy/buffer: request body over limit, err: %v", err)
			b.errHandler.ServeHTTP(w, req, err)

			return
		}

		// Read the body while keeping limits in mind. This reader controls the maximum bytes
		// to read into memory and disk. This reader returns an error if the total request size exceeds the
		// predefined MaxSizeBytes. This can occur if we got chunked request, in this case ContentLength would be set to -1
		// and the reader would be unbounded bufio in the http.Server
		var err error

		body, err = multibuf.New(req.Body, multibuf.MaxBytes(b.maxRequestBodyBytes), multibuf.MemBytes(b.memRequestBodyBytes), multibuf.TempDir(b.tempDir))
		if err != nil || body == nil {
			if req.Context().Err() != nil {
				b.log.Error("vulcand/oxy/buffer: error when reading request body, err: %v", req.Context().Err())
				b.errHandler.ServeHTTP(w, req, &requestBodyError{err: req.Context().Err()})

				return
			}

			b.log.Error("vulcand/oxy/buffer: error when reading request body, err: %v", err)
			b.errHandler.ServeHTTP(w, req, &requestBodyError{err: err})

			return
		}

		// Set request body to buffered reader that can replay the read and execute Seek
		// Note that we don't change the original request body as it's handled by the http server,
		// and we don't want to mess with standard library
		defer func() {
			if body != nil {
				errClose := body.Close()
				if errClose != nil {
					b.log.Error("vulcand/oxy/buffer: failed to close body, err: %v", errClose)
				}
			}
		}()

		// We need to set ContentLength based on known request size. The incoming request may have been
		// set without content length or using chunked TransferEncoding
		totalSize, err = body.Size()
		if err != nil {
			b.log.Error("vulcand/oxy/buffer: failed to get request size, err: %v", err)
			b.errHandler.ServeHTTP(w, req, err)

			return
		}

		if totalSize == 0 {
			body = nil
		}

		outReq = b.copyRequest(req, body, totalSize)
	}

	if b.disableResponse {
		b.next.ServeHTTP(w, outReq)
		return
	}

	attempt := 1

	for {
		var done bool

		outReq, done = b.serveAttempt(w, req, outReq, body, totalSize, attempt)
		if done {
			return
		}

		attempt++
	}
}

func (b *Buffer) serveAttempt(w http.ResponseWriter, req, outReq *http.Request, body multibuf.MultiReader, totalSize int64, attempt int) (*http.Request, bool) {
	// We create a special writer that will limit the response size, buffer it to disk if necessary
	writer, err := multibuf.NewWriterOnce(
		multibuf.MaxBytes(b.maxResponseBodyBytes),
		multibuf.MemBytes(b.memResponseBodyBytes),
		multibuf.TempDir(b.tempDir),
	)
	if err != nil {
		b.log.Error("vulcand/oxy/buffer: failed create response writer, err: %v", err)
		b.errHandler.ServeHTTP(w, req, err)

		return outReq, true
	}

	// We are mimicking http.ResponseWriter to replace writer with our special writer
	bw := &bufferWriter{
		header:         make(http.Header),
		code:           b.defaultStatusCode,
		buffer:         writer,
		responseWriter: w,
		log:            b.log,
	}
	defer bw.Close()

	b.next.ServeHTTP(bw, outReq)

	if bw.hijacked {
		b.log.Debug("vulcand/oxy/buffer: connection was hijacked downstream. Not taking any action in buffer.")

		return outReq, true
	}

	if bw.writeError != nil {
		b.log.Error("vulcand/oxy/buffer: failed to copy response, err: %v", bw.writeError)
		b.errHandler.ServeHTTP(w, req, bw.writeError)

		return outReq, true
	}

	var reader multibuf.MultiReader

	if bw.expectBody(outReq) {
		if _, err := writer.Write([]byte{}); err != nil {
			b.log.Error("vulcand/oxy/buffer: failed to initialize response writer, err: %v", err)
			b.errHandler.ServeHTTP(w, req, err)

			return outReq, true
		}

		rdr, err := writer.Reader()
		if err != nil {
			b.log.Error("vulcand/oxy/buffer: failed to read response, err: %v", err)
			b.errHandler.ServeHTTP(w, req, err)

			return outReq, true
		}
		defer rdr.Close()

		reader = rdr
	}

	if b.retryPredicate == nil || attempt > DefaultMaxRetryAttempts ||
		req.Context().Err() != nil ||
		!b.retryPredicate(&predicateContext{r: req, attempt: attempt, responseCode: bw.code}) {
		utils.CopyHeaders(w.Header(), bw.Header())

		w.WriteHeader(bw.code)

		if reader != nil {
			_, _ = io.Copy(w, reader)
		}

		return outReq, true
	}

	if body != nil {
		if _, err := body.Seek(0, 0); err != nil {
			b.log.Error("vulcand/oxy/buffer: failed to rewind request body, err: %v", err)
			b.errHandler.ServeHTTP(w, req, err)

			return outReq, true
		}
	}

	b.log.Debug("vulcand/oxy/buffer: retry Request(%v %v) attempt %v", req.Method, req.URL, attempt+1)

	return b.copyRequest(req, body, totalSize), false
}

func (b *Buffer) copyRequest(req *http.Request, body io.ReadCloser, bodySize int64) *http.Request {
	o := *req

	o.URL = utils.CopyURL(req.URL)

	o.Header = make(http.Header)
	utils.CopyHeaders(o.Header, req.Header)

	o.ContentLength = bodySize

	// remove TransferEncoding that could have been previously set because we have transformed the request from chunked encoding
	o.TransferEncoding = []string{}

	// http.Transport will close the request body on any error, we are controlling the close process ourselves, so we override the closer here
	if body == nil {
		o.Body = io.NopCloser(req.Body)
	} else {
		o.Body = io.NopCloser(body.(io.Reader))
	}

	return &o
}

func (b *Buffer) checkLimit(req *http.Request) error {
	if b.maxRequestBodyBytes <= 0 {
		return nil
	}

	if req.ContentLength > b.maxRequestBodyBytes {
		return &multibuf.MaxSizeReachedError{MaxSize: b.maxRequestBodyBytes}
	}

	return nil
}

type bufferWriter struct {
	header         http.Header
	code           int
	buffer         multibuf.WriterOnce
	responseWriter http.ResponseWriter
	hijacked       bool
	writeError     error
	log            utils.Logger
}

func (b *bufferWriter) Close() error {
	return b.buffer.Close()
}

func (b *bufferWriter) Header() http.Header {
	return b.header
}

func (b *bufferWriter) Write(buf []byte) (int, error) {
	length, err := b.buffer.Write(buf)
	if err != nil {
		// Since go1.11 (https://github.com/golang/go/commit/8f38f28222abccc505b9a1992deecfe3e2cb85de)
		// if the writer returns an error, the reverse proxy panics
		b.log.Error("write: %v", err)

		length = len(buf)

		b.writeError = err
	}

	return length, nil
}

// WriteHeader sets rw.Code.
func (b *bufferWriter) WriteHeader(code int) {
	b.code = code
}

// Hijack This allows connections to be hijacked for websockets for instance.
func (b *bufferWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(b.responseWriter).Hijack()
	if err == nil {
		b.hijacked = true

		return conn, rw, nil
	}

	if errors.Is(err, http.ErrNotSupported) {
		b.log.Warn("Upstream ResponseWriter of type %v does not implement http.Hijacker.", reflect.TypeOf(b.responseWriter))
	}

	return nil, nil, err
}

// FlushError returns http.ErrNotSupported: the response is only written once fully buffered, so it cannot be flushed.
func (b *bufferWriter) FlushError() error {
	return http.ErrNotSupported
}

// Unwrap returns the upstream ResponseWriter, used by http.ResponseController.
func (b *bufferWriter) Unwrap() http.ResponseWriter {
	return b.responseWriter
}

// RFC2616 #4.4.
func (b *bufferWriter) expectBody(r *http.Request) bool {
	if r.Method == http.MethodHead {
		return false
	}

	if (b.code >= 100 && b.code < 200) || b.code == 204 || b.code == 304 {
		return false
	}

	// refer to https://github.com/vulcand/oxy/issues/113
	// if b.header.Get("Content-Length") == "" && b.header.Get("Transfer-Encoding") == "" {
	// 	return false
	// }
	if b.header.Get("Content-Length") == "0" {
		return false
	}

	// Support for gRPC, gRPC Web.
	if grpcStatus := b.header.Get("Grpc-Status"); grpcStatus != "" && grpcStatus != "0" {
		return false
	}

	return true
}

// SizeErrHandler Size error handler.
type SizeErrHandler struct{}

func (e *SizeErrHandler) ServeHTTP(w http.ResponseWriter, req *http.Request, err error) {
	if bodyErr, ok := errors.AsType[*requestBodyError](err); ok && isClientError(bodyErr.err) {
		w.WriteHeader(utils.StatusClientClosedRequest)
		_, _ = w.Write([]byte(utils.StatusClientClosedRequestText))

		return
	}

	if _, ok := errors.AsType[*multibuf.MaxSizeReachedError](err); ok {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = w.Write([]byte(http.StatusText(http.StatusRequestEntityTooLarge)))

		return
	}

	utils.DefaultHandler.ServeHTTP(w, req, err)
}

// requestBodyError wraps an error that occurred while reading the client request body.
type requestBodyError struct {
	err error
}

func (e *requestBodyError) Error() string { return e.err.Error() }

func (e *requestBodyError) Unwrap() error { return e.err }

// isClientError checks if the error of a request body read is caused by the client (timeout, disconnection, cancellation).
func isClientError(err error) bool {
	if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
		return true
	}

	return errors.Is(err, context.Canceled) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE)
}
