package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// minAccessKeyLength keeps access keys out of reach of guessing. Keys use
// characters that links and cookies carry unchanged.
const (
	minAccessKeyLength  = 16
	accessKeyCharacters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_.~"
)

// SetAccessKey requires every request, except health and readiness checks,
// to present key: once through the sign-in page or a link, which store a
// session cookie, or as a bearer token. A /#key= link keeps the key in the
// browser, where a ?key= link shows it to every proxy on the way. Striem has no accounts, so a key lets a CTF give each
// team a deployment only that team can open. An empty key disables the check.
func (s *Server) SetAccessKey(key string) error {
	if key != "" && (len(key) < minAccessKeyLength || strings.TrimLeft(key, accessKeyCharacters) != "") {
		return errors.New("access key must have at least 16 letters, digits, '-', '_', '.' or '~'")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if key == "" {
		s.accessKeyHash, s.accessSession = nil, ""
		return nil
	}
	hash := sha256.Sum256([]byte(key))
	s.accessKeyHash = hash[:]
	s.accessSession = accessSessionToken(key)
	return nil
}

// accessSessionToken is what the access cookie holds instead of the key
// itself, so a leaked cookie cannot be turned back into the access link.
func accessSessionToken(key string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("striem access session v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

// secureCookiePrefix makes browsers accept the cookie only over HTTPS, for
// this host and path "/".
const secureCookiePrefix = "__Host-"

// requestIsHTTPS reports whether the browser reached Striem over HTTPS:
// directly, or through the trusted reverse proxy, which reports the scheme
// it received in X-Forwarded-Proto.
func (s *Server) requestIsHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	s.mu.RLock()
	trustProxy := s.clientIPHeader != "" || s.secureCookies
	s.mu.RUnlock()
	return trustProxy && strings.EqualFold(strings.TrimSpace(lastHeaderValue(r.Header, "X-Forwarded-Proto")), "https")
}

// lastHeaderValue is the last comma-separated entry of the last line of
// header name: the one a trusted proxy appended, whether it extended the
// client's line or added a line of its own.
func lastHeaderValue(h http.Header, name string) string {
	lines := h.Values(name)
	if len(lines) == 0 {
		return ""
	}
	values := strings.Split(lines[len(lines)-1], ",")
	return values[len(values)-1]
}

// SetSecureCookies tells Striem that browsers always reach it over HTTPS,
// through a proxy that reports X-Forwarded-Proto, so the access cookie can
// be restricted to HTTPS even when no client IP header is configured.
func (s *Server) SetSecureCookies(secure bool) {
	s.mu.Lock()
	s.secureCookies = secure
	s.mu.Unlock()
}

type accessContextKey struct{}

// hasAccess reports whether the request presented the access key, or no key
// is required.
func hasAccess(ctx context.Context) bool {
	granted, _ := ctx.Value(accessContextKey{}).(bool)
	return granted
}

// accessCookieName differs per key, so deployments sharing a host name on
// different ports keep their own cookies.
func accessCookieName(keyHash []byte) string {
	return "striem_access_" + hex.EncodeToString(keyHash[:4])
}

func matchesAccessKey(keyHash []byte, candidate string) bool {
	hash := sha256.Sum256([]byte(candidate))
	return subtle.ConstantTimeCompare(hash[:], keyHash) == 1
}

func (s *Server) requireAccessKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.RLock()
		keyHash, session := s.accessKeyHash, s.accessSession
		s.mu.RUnlock()
		if keyHash == nil {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), accessContextKey{}, true)))
			return
		}
		cookieName := accessCookieName(keyHash)
		secure := s.requestIsHTTPS(r)
		query := r.URL.Query()
		if query.Has("key") {
			if !matchesAccessKey(keyHash, query.Get("key")) {
				s.logAccess(r, false, "link")
				denyAccess(w, r, true)
				return
			}
			s.logAccess(r, true, "link")
			s.setAccessCookie(w, cookieName, session, secure)
			// Drop the key from the address bar and history.
			query.Del("key")
			// The path stays on this site: "//host" would leave it.
			location := url.URL{Path: "/" + strings.TrimLeft(r.URL.Path, "/\\"), RawQuery: query.Encode()}
			http.Redirect(w, r, location.RequestURI(), http.StatusSeeOther)
			return
		}
		if r.URL.Path == "/access" && r.Method == http.MethodPost {
			s.signIn(w, r, keyHash, cookieName, session, secure)
			return
		}
		if r.URL.Path == "/access.js" {
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.Write([]byte(accessScript))
			return
		}
		if r.URL.Path == "/icon.svg" {
			// The sign-in page shows it.
			next.ServeHTTP(w, r)
			return
		}
		granted, wrong := false, false
		for _, name := range []string{secureCookiePrefix + cookieName, cookieName} {
			cookie, err := r.Cookie(name)
			if err != nil {
				continue
			}
			if subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(session)) == 1 {
				granted = true
				break
			}
			// Cookies set before session tokens held the key itself;
			// replace them with a session token.
			if matchesAccessKey(keyHash, cookie.Value) {
				s.setAccessCookie(w, cookieName, session, secure)
				granted = true
				break
			}
		}
		if !granted {
			if token, found := bearerToken(r.Header.Get("Authorization")); found {
				granted = matchesAccessKey(keyHash, token)
				wrong = !granted
			}
		}
		if granted {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), accessContextKey{}, true)))
			return
		}
		if r.URL.Path == "/api/health" || r.URL.Path == "/api/ready" {
			next.ServeHTTP(w, r)
			return
		}
		if wrong {
			s.logAccess(r, false, "bearer")
		}
		denyAccess(w, r, false)
	})
}

// signIn checks the key posted by the sign-in page.
func (s *Server) signIn(w http.ResponseWriter, r *http.Request, keyHash []byte, cookieName, session string, secure bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if !sameOrigin(r) || r.ParseForm() != nil {
		writeAccessPage(w, http.StatusBadRequest, "The request could not be verified. Try again.")
		return
	}
	if !matchesAccessKey(keyHash, strings.TrimSpace(r.PostForm.Get("key"))) {
		s.logAccess(r, false, "form")
		writeAccessPage(w, http.StatusUnauthorized, "That key is not right.")
		return
	}
	s.logAccess(r, true, "form")
	s.setAccessCookie(w, cookieName, session, secure)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// logAccess records an attempt to use the access key, never the key itself.
func (s *Server) logAccess(r *http.Request, granted bool, method string) {
	s.metrics.access(granted)
	if !s.accessLogs.allow(time.Now()) {
		return
	}
	if granted {
		s.logger.Info("access granted", "client", s.clientKey(r), "method", method)
	} else {
		s.logger.Warn("access denied: wrong key", "client", s.clientKey(r), "method", method)
	}
}

// setAccessCookie stores the session token. Over HTTPS the cookie carries
// the __Host- prefix and Secure, so browsers never send it in clear text.
func (s *Server) setAccessCookie(w http.ResponseWriter, name, session string, secure bool) {
	cookie := &http.Cookie{
		Name: name, Value: session, Path: "/", MaxAge: 30 * 24 * 60 * 60,
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
	}
	if secure {
		cookie.Name = secureCookiePrefix + name
		cookie.Secure = true
		// Remove an older cookie that lacks the prefix.
		http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	}
	http.SetCookie(w, cookie)
}

func denyAccess(w http.ResponseWriter, r *http.Request, wrong bool) {
	if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/metrics" {
		writeError(w, http.StatusUnauthorized, "this deployment requires its access key", nil)
		return
	}
	message := ""
	if wrong {
		message = "That key is not right."
	}
	writeAccessPage(w, http.StatusUnauthorized, message)
}

// accessPage is the sign-in page. It works without its script, which only
// submits the key of a /#key= link.
const accessPage = `<!doctype html>
<html lang="en">
<meta charset="utf-8">
<meta name="viewport" content="width=device-width">
<title>Sign in - Striem</title>
<link rel="icon" type="image/svg+xml" href="/icon.svg">
<style>
:root { color-scheme: light dark; font: 14px/1.5 Inter, system-ui, sans-serif }
body { margin: 0; min-height: 100vh; display: grid; place-items: center }
form { width: 300px; display: grid; gap: 8px }
h1 { display: flex; align-items: center; gap: 10px; font-size: 18px; margin: 0 0 8px }
input, button { font: inherit; padding: 7px 10px; border: 1px solid #8a8f98; border-radius: 4px }
button { background: #2458d3; border-color: #2458d3; color: #fff; cursor: pointer }
p { margin: 0 }
</style>
<body>
<main>
<form method="post" action="/access">
<h1><img src="/icon.svg" alt="" width="24" height="24">Striem</h1>
<label for="key">Access key from your organizers</label>
<input id="key" name="key" type="password" autocomplete="current-password" required autofocus>
<p role="alert">%s</p>
<button>Sign in</button>
</form>
</main>
<script src="/access.js"></script>
</body>
</html>
`

// accessScript signs in with the key of a /#key= link, dropping it from the
// address bar. Any other fragment, such as a shared query, is carried over
// to the workspace.
const accessScript = `const form = document.querySelector('form');
const fragment = new URLSearchParams(location.hash.slice(1));
const key = fragment.get('key');
if (key) {
  fragment.delete('key');
  history.replaceState(null, '', '/' + (fragment.size ? '#' + fragment : ''));
}
if (fragment.size) form.action = '/access#' + fragment;
if (key) {
  form.elements.key.value = key;
  form.submit();
}
`

// writeAccessPage writes the sign-in page; message is trusted text.
func writeAccessPage(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	// Under no-referrer browsers post the form with "Origin: null", which
	// signIn would refuse.
	w.Header().Set("Referrer-Policy", "same-origin")
	w.WriteHeader(status)
	io.WriteString(w, strings.Replace(accessPage, "%s", message, 1))
}

// bearerToken reads an Authorization header; the scheme is case-insensitive.
func bearerToken(header string) (string, bool) {
	scheme, token, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	return strings.TrimSpace(token), true
}
