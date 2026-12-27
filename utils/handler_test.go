package utils

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDefaultHandlerErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		h := w.(http.Hijacker)
		conn, _, _ := h.Hijack()
		conn.Close()
	}))
	t.Cleanup(srv.Close)

	request, err := http.NewRequest(http.MethodGet, srv.URL, strings.NewReader(""))
	require.NoError(t, err)

	_, err = http.DefaultTransport.RoundTrip(request)

	w := NewBufferWriter(NopWriteCloser(&bytes.Buffer{}), &NoopLogger{})

	DefaultHandler.ServeHTTP(w, nil, err)

	assert.Equal(t, http.StatusBadGateway, w.Code)
}

func TestDefaultHandlerWrappedTimeout(t *testing.T) {
	w := httptest.NewRecorder()

	// net/http wraps os.ErrDeadlineExceeded when an HTTP/2 stream hits its read timeout.
	DefaultHandler.ServeHTTP(w, nil, fmt.Errorf("%w", os.ErrDeadlineExceeded))

	assert.Equal(t, http.StatusGatewayTimeout, w.Code)
}
