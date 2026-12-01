package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
)

const testAccessKey = "team-7_k3y.0123456789"

func accessServer(t *testing.T) *httptest.Server {
	t.Helper()
	apiServer := New(testStore(t), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := apiServer.SetAccessKey(testAccessKey); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(apiServer.Handler())
	t.Cleanup(server.Close)
	return server
}

func TestAccessKeyGuardsEveryRouteButHealthChecks(t *testing.T) {
	server := accessServer(t)
	for _, path := range []string{"/", "/kusto.html", "/api/questions", "/api/schema", "/api/kusto/capabilities", "/?key=wrong-key-0123456789"} {
		response, err := http.Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s without the key = %d, want 401", path, response.StatusCode)
		}
	}
	response := queryAPI(t, server.URL, "print 1")
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Errorf("query without the key = %d, want 401", response.StatusCode)
	}
	for _, path := range []string{"/api/health", "/api/ready"} {
		response, err := http.Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Errorf("%s = %d, want 200 for health checks", path, response.StatusCode)
		}
	}
}

func TestAccessLinkSetsCookieAndDropsTheKey(t *testing.T) {
	server := accessServer(t)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar}
	response, err := client.Get(server.URL + "/?q=Events&key=" + testAccessKey)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), "<html") {
		t.Fatalf("access link = %d", response.StatusCode)
	}
	if final := response.Request.URL; final.Query().Has("key") || final.Query().Get("q") != "Events" {
		t.Errorf("redirected to %s, want the key removed and other parameters kept", final)
	}
	cookies := jar.Cookies(response.Request.URL)
	if len(cookies) != 1 || !strings.HasPrefix(cookies[0].Name, "striem_access_") {
		t.Fatalf("cookies = %v", cookies)
	}
	questions, err := client.Get(server.URL + "/api/questions")
	if err != nil {
		t.Fatal(err)
	}
	questions.Body.Close()
	if questions.StatusCode != http.StatusOK {
		t.Errorf("questions with the cookie = %d", questions.StatusCode)
	}
	request, _ := http.NewRequest(http.MethodGet, server.URL+"/api/questions", nil)
	request.Header.Set("Authorization", "Bearer "+testAccessKey)
	bearer, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	bearer.Body.Close()
	if bearer.StatusCode != http.StatusOK {
		t.Errorf("questions with a bearer key = %d", bearer.StatusCode)
	}
}

func TestAccessKeyValidation(t *testing.T) {
	server := &Server{}
	for _, key := range []string{"short", "has spaces in the key", "semi;colon-0123456789", "ünïcode-0123456789"} {
		if err := server.SetAccessKey(key); err == nil {
			t.Errorf("SetAccessKey(%q) was accepted", key)
		}
	}
	if err := server.SetAccessKey(""); err != nil || server.accessKeyHash != nil {
		t.Errorf("empty key = %v, %v; want the check disabled", server.accessKeyHash, err)
	}
}

// The cookie holds a session token rather than the key, cookies from before
// session tokens still work and are replaced, and behind a trusted HTTPS
// proxy the cookie is Secure with the __Host- prefix.
func TestAccessCookieHoldsASessionToken(t *testing.T) {
	apiServer := New(testStore(t), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := apiServer.SetAccessKey(testAccessKey); err != nil {
		t.Fatal(err)
	}
	handler := apiServer.Handler()
	link := httptest.NewRequest(http.MethodGet, "/?key="+testAccessKey, nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, link)
	cookies := recorder.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Value == testAccessKey || strings.Contains(cookies[0].Value, testAccessKey) || cookies[0].Secure {
		t.Fatalf("cookies over HTTP = %v", cookies)
	}
	name := cookies[0].Name

	legacy := httptest.NewRequest(http.MethodGet, "/api/questions", nil)
	legacy.AddCookie(&http.Cookie{Name: name, Value: testAccessKey})
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, legacy)
	if recorder.Code != http.StatusOK {
		t.Fatalf("legacy cookie = %d", recorder.Code)
	}
	if upgraded := recorder.Result().Cookies(); len(upgraded) != 1 || upgraded[0].Value != cookies[0].Value {
		t.Fatalf("legacy cookie was not replaced: %v", upgraded)
	}

	apiServer.SetClientIPHeader("X-Real-IP")
	proxied := httptest.NewRequest(http.MethodGet, "/?key="+testAccessKey, nil)
	proxied.Header.Set("X-Forwarded-Proto", "https")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, proxied)
	var secure *http.Cookie
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.MaxAge > 0 {
			secure = cookie
		}
	}
	if secure == nil || !secure.Secure || secure.Name != "__Host-"+name || secure.Path != "/" || secure.Domain != "" {
		t.Fatalf("cookie behind an HTTPS proxy = %v", recorder.Result().Cookies())
	}
	withSecure := httptest.NewRequest(http.MethodGet, "/api/questions", nil)
	withSecure.AddCookie(&http.Cookie{Name: secure.Name, Value: secure.Value})
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, withSecure)
	if recorder.Code != http.StatusOK {
		t.Fatalf("__Host- cookie = %d", recorder.Code)
	}
}

// Readiness answers health checkers without the key, but names the
// deployment only to visitors who have it.
func TestReadinessHidesTheChallengeNameWithoutAccess(t *testing.T) {
	apiServer := New(testStore(t), slog.New(slog.NewTextHandler(io.Discard, nil)))
	apiServer.SetChallengeName("Northstar")
	if err := apiServer.SetAccessKey(testAccessKey); err != nil {
		t.Fatal(err)
	}
	handler := apiServer.Handler()
	for _, test := range []struct {
		bearer bool
		want   bool
	}{{false, false}, {true, true}} {
		request := httptest.NewRequest(http.MethodGet, "/api/ready", nil)
		if test.bearer {
			request.Header.Set("Authorization", "Bearer "+testAccessKey)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK || strings.Contains(recorder.Body.String(), "Northstar") != test.want {
			t.Errorf("bearer=%v: %d %s", test.bearer, recorder.Code, recorder.Body)
		}
	}
}
