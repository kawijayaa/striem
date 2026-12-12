package api

import (
	"strings"
	"testing"
)

func TestBlocksAIAgents(t *testing.T) {
	h := newServer(t, true).Handler()
	for _, ua := range []string{
		"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; GPTBot/1.2; +https://openai.com/gptbot)",
		"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko); compatible; ChatGPT-User/1.0; +https://openai.com/bot",
		"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; ClaudeBot/1.0; +claudebot@anthropic.com)",
		"Claude-User/1.0",
		"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; PerplexityBot/1.0; +https://perplexity.ai/perplexitybot)",
		"CCBot/2.0 (https://commoncrawl.org/faq/)",
		"meta-externalagent/1.1 (+https://developers.facebook.com/docs/sharing/webmasters/crawler)",
	} {
		if w := get(h, "/", "User-Agent", ua); w.Code != 403 {
			t.Errorf("%q: page %d", ua, w.Code)
		}
		if w := post(h, "/api/query", `{"query":"Logs | count"}`, "User-Agent", ua); w.Code != 403 {
			t.Errorf("%q: query %d", ua, w.Code)
		}
		// robots.txt still tells it to stay away.
		if w := get(h, "/robots.txt", "User-Agent", ua); w.Code != 200 || !strings.Contains(w.Body.String(), "Disallow: /") {
			t.Errorf("%q: robots.txt %d %q", ua, w.Code, w.Body)
		}
	}
	for _, ua := range []string{
		"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Safari/537.36",
		"Mozilla/5.0 (X11; Linux x86_64; rv:144.0) Gecko/20100101 Firefox/144.0",
		"curl/8.17.0",
		"",
	} {
		if w := post(h, "/api/query", `{"query":"Logs | count"}`, "User-Agent", ua); w.Code != 200 {
			t.Errorf("%q: query %d %s", ua, w.Code, w.Body)
		}
	}
	if w := get(h, "/"); w.Header().Get("X-Robots-Tag") == "" {
		t.Error("pages ask not to be indexed or used for AI")
	}
}
