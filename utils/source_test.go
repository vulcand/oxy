package utils

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewExtractor(t *testing.T) {
	testCases := []struct {
		desc     string
		variable string
		setup    func(req *http.Request)
		expected string
		errNew   bool
		errExtr  bool
	}{
		{
			desc:     "client.ip",
			variable: "client.ip",
			setup:    func(req *http.Request) { req.RemoteAddr = "10.0.0.1:1234" },
			expected: "10.0.0.1",
		},
		{
			desc:     "client.ip without port",
			variable: "client.ip",
			setup:    func(req *http.Request) { req.RemoteAddr = "10.0.0.1" },
			expected: "10.0.0.1",
		},
		{
			desc:     "client.ip IPv6 with port",
			variable: "client.ip",
			setup:    func(req *http.Request) { req.RemoteAddr = "[2001:db8::1]:1234" },
			expected: "2001:db8::1",
		},
		{
			desc:     "client.ip IPv6 loopback with port",
			variable: "client.ip",
			setup:    func(req *http.Request) { req.RemoteAddr = "[::1]:1234" },
			expected: "::1",
		},
		{
			desc:     "client.ip IPv6 without port",
			variable: "client.ip",
			setup:    func(req *http.Request) { req.RemoteAddr = "2001:db8::1" },
			expected: "2001:db8::1",
		},
		{
			desc:     "client.ip empty",
			variable: "client.ip",
			setup:    func(req *http.Request) { req.RemoteAddr = "" },
			errExtr:  true,
		},
		{
			desc:     "request.host",
			variable: "request.host",
			setup:    func(req *http.Request) { req.Host = "example.com" },
			expected: "example.com",
		},
		{
			desc:     "request.header",
			variable: "request.header.X-Foo",
			setup:    func(req *http.Request) { req.Header.Set("X-Foo", "bar") },
			expected: "bar",
		},
		{
			desc:     "request.header missing",
			variable: "request.header.X-Foo",
			setup:    func(_ *http.Request) {},
			expected: "",
		},
		{
			desc:     "request.header empty name",
			variable: "request.header.",
			errNew:   true,
		},
		{
			desc:     "unsupported",
			variable: "foo",
			errNew:   true,
		},
		{
			desc:     "empty",
			variable: "",
			errNew:   true,
		},
	}

	for _, test := range testCases {
		t.Run(test.desc, func(t *testing.T) {
			extractor, err := NewExtractor(test.variable)
			if test.errNew {
				require.Error(t, err)
				assert.Nil(t, extractor)

				return
			}

			require.NoError(t, err)
			require.NotNil(t, extractor)

			req := httptest.NewRequest(http.MethodGet, "http://localhost/", nil)
			test.setup(req)

			token, amount, err := extractor.Extract(req)
			if test.errExtr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, test.expected, token)
			assert.Equal(t, int64(1), amount)
		})
	}
}
