package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// minAccessKeyLength keeps access keys out of reach of guessing. Keys use
// characters that links and cookies carry unchanged.
const (
	minAccessKeyLength  = 16
	accessKeyCharacters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_.~"
)

// SetAccessKey requires every request, except health and readiness checks,
// to present key: once through a ?key= link, which stores it in a cookie, or
// as a bearer token. Striem has no accounts, so a key lets a CTF give each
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
				denyAccess(w, r)
				return
			}
			s.setAccessCookie(w, cookieName, session, secure)
			// Drop the key from the address bar and history.
			query.Del("key")
			// The path stays on this site: "//host" would leave it.
			location := url.URL{Path: "/" + strings.TrimLeft(r.URL.Path, "/\\"), RawQuery: query.Encode()}
			http.Redirect(w, r, location.RequestURI(), http.StatusSeeOther)
			return
		}
		granted := false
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
			if token, found := bearerToken(r.Header.Get("Authorization")); found && matchesAccessKey(keyHash, token) {
				granted = true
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
		denyAccess(w, r)
	})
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

func denyAccess(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeError(w, http.StatusUnauthorized, "this deployment requires its access link", nil)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusUnauthorized)
	w.Write([]byte("This Striem deployment requires its access link. Open the link your organizers provided.\n"))
}

// bearerToken reads an Authorization header; the scheme is case-insensitive.
func bearerToken(header string) (string, bool) {
	scheme, token, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	return strings.TrimSpace(token), true
}
