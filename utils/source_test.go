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
		desc        string
		variable    string
		expectedErr string
	}{
		{
			desc:     "client.ip",
			variable: "client.ip",
		},
		{
			desc:     "request.host",
			variable: "request.host",
		},
		{
			desc:     "request.header",
			variable: "request.header.X-Foo",
		},
		{
			desc:        "request.header empty name",
			variable:    "request.header.",
			expectedErr: "wrong header: ",
		},
		{
			desc:        "unsupported",
			variable:    "foo",
			expectedErr: "unsupported limiting variable: 'foo'",
		},
		{
			desc:        "empty",
			variable:    "",
			expectedErr: "unsupported limiting variable: ''",
		},
	}

	for _, test := range testCases {
		t.Run(test.desc, func(t *testing.T) {
			extractor, err := NewExtractor(test.variable)
			if test.expectedErr != "" {
				require.EqualError(t, err, test.expectedErr)
				assert.Nil(t, extractor)

				return
			}

			require.NoError(t, err)
			assert.NotNil(t, extractor)
		})
	}
}

func TestExtractor_Extract(t *testing.T) {
	testCases := []struct {
		desc        string
		variable    string
		setup       func(req *http.Request)
		expected    string
		expectedErr string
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
			desc:        "client.ip empty",
			variable:    "client.ip",
			setup:       func(req *http.Request) { req.RemoteAddr = "" },
			expectedErr: "failed to parse client IP: ",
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
	}

	for _, test := range testCases {
		t.Run(test.desc, func(t *testing.T) {
			extractor, err := NewExtractor(test.variable)
			require.NoError(t, err)

			req := httptest.NewRequest(http.MethodGet, "http://localhost/", nil)
			test.setup(req)

			token, amount, err := extractor.Extract(req)
			if test.expectedErr != "" {
				require.EqualError(t, err, test.expectedErr)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, test.expected, token)
			assert.Equal(t, int64(1), amount)
		})
	}
}
