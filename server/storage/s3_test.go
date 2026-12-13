package storage

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/crestalnetwork/intentkit/server/config"
)

func TestPingDoesNotBootstrap(t *testing.T) {
	for _, status := range []int{200, 403, 404} {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			assert.Equal(t, http.MethodHead, r.Method)
			assert.Equal(t, "/static", r.URL.Path)
			w.WriteHeader(status)
		}))
		store := New(&config.Config{S3: config.S3{Bucket: "static", EndpointURL: srv.URL, CDNURL: srv.URL, AccessKeyID: "test", SecretAccessKey: "test"}}, srv.Client())
		assert.Equal(t, status == 200, store.Ping(t.Context()) == nil)
		srv.Close()
		assert.EqualValues(t, 1, calls.Load())
	}
}

func TestBootstrap(t *testing.T) {
	for _, status := range []int{200, 403, 404} {
		var writes atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "HEAD" {
				w.WriteHeader(status)
				return
			}
			assert.Equal(t, "PUT", r.Method)
			if writes.Add(1) == 2 {
				assert.True(t, r.URL.Query().Has("policy"))
				data, _ := io.ReadAll(r.Body)
				assert.Contains(t, string(data), "s3:GetObject")
				assert.NotContains(t, string(data), "s3:ListBucket")
			}
		}))
		store := New(&config.Config{S3: config.S3{Bucket: "static", EndpointURL: srv.URL, CDNURL: srv.URL, AccessKeyID: "test", SecretAccessKey: "test"}}, srv.Client())
		err := store.Bootstrap(t.Context())
		assert.Equal(t, status == 403, err != nil)
		assert.Equal(t, status == 404, writes.Load() == 2)
		srv.Close()
	}
}
