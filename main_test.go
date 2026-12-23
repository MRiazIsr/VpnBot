package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// Выдуманные, по форме как настоящие.
const (
	subToken = "11111111-2222-3333-4444-555555555555"
	probeKey = "12-0123456789abcdef"
)

// Токен подписки и ключ зонда — учётные данные: в journald они не попадают ни
// строкой запроса, ни строкой перенаправления, ни выводом Recovery.
func TestNewEngine_LogsHidePersonalPaths(t *testing.T) {
	var out, errOut bytes.Buffer
	r := newEngine(&out, &errOut, "")
	ok := func(c *gin.Context) { c.Status(http.StatusOK) }
	r.GET("/sub/:token", ok)
	r.GET("/sub-ruvds/:token", func(*gin.Context) { panic("boom") })
	r.GET("/check/blob.bin", ok)
	r.GET("/check/:key/targets", ok)
	r.GET("/app/:key/", ok)
	r.GET("/api/stats", ok)

	for _, c := range []struct {
		path string
		code int
		log  string // что остаётся в журнале запросов
	}{
		{"/sub/" + subToken, 200, `"/sub/REDACTED"`},
		{"/sub/" + subToken + "?a=1", 200, `"/sub/REDACTED?a=1"`},
		{"/sub/" + subToken + "/", 301, `/sub/REDACTED --> /sub/REDACTED`},
		{"/sub-ruvds/" + subToken, 500, `"/sub-ruvds/REDACTED"`},
		{"/check/" + probeKey + "/targets", 200, `"/check/REDACTED/targets"`},
		{"/check/" + probeKey + "/none", 404, `"/check/REDACTED/none"`},
		{"/check/blob.bin", 200, `"/check/blob.bin"`},
		{"/app/" + probeKey + "/", 200, `"/app/REDACTED/"`},
		{"/api/stats?days=7", 200, `"/api/stats?days=7"`},
	} {
		out.Reset()
		req := httptest.NewRequest(http.MethodGet, c.path, nil)
		req.Header.Set("Referer", "https://site.test/check/"+probeKey+"/")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != c.code {
			t.Errorf("%s: code %d, want %d", c.path, w.Code, c.code)
		}
		if !strings.Contains(out.String(), c.log) {
			t.Errorf("%s: no %q in log: %s", c.path, c.log, out.String())
		}
		if s := out.String(); strings.Contains(s, subToken) || strings.Contains(s, probeKey) {
			t.Errorf("%s: secret in request log: %s", c.path, s)
		}
	}

	s := errOut.String()
	for _, want := range []string{"panic recovered", "boom", "GET /sub-ruvds/REDACTED HTTP/1.1", "main_test.go"} {
		if !strings.Contains(s, want) {
			t.Errorf("Recovery output lost %q: %s", want, s)
		}
	}
	if strings.Contains(s, subToken) || strings.Contains(s, probeKey) {
		t.Errorf("secret in Recovery output: %s", s)
	}
}
