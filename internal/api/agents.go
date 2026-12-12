package api

import (
	"net/http"
	"strings"
)

// aiAgentTokens appear in the user agents of AI crawlers and of the
// fetchers AI assistants use for their users. Matching is by lowercase
// substring. A user agent is easy to change, so this stops well-behaved
// agents and casual use, not a determined player.
var aiAgentTokens = []string{
	// OpenAI
	"gptbot", "chatgpt", "oai-searchbot", "openai",
	// Anthropic
	"claudebot", "claude-user", "claude-searchbot", "claude-web", "anthropic-ai",
	// Perplexity
	"perplexitybot", "perplexity-user",
	// Google, Meta, Amazon, ByteDance and other model makers
	"google-cloudvertexbot", "googleother", "meta-externalagent", "meta-externalfetcher",
	"facebookbot", "amazonbot", "bytespider", "cohere-ai", "cohere-training-data-crawler",
	"mistralai-user", "duckassistbot", "deepseekbot", "grokbot", "pangubot",
	// Training data crawlers
	"ccbot", "ai2bot", "diffbot", "youbot", "timpibot", "imagesiftbot",
	"img2dataset", "omgili", "webzio-extended", "iaskspider", "kangaroo bot",
}

// robotsTxt asks every crawler to stay out: a challenge deployment has
// nothing to index, and AI crawlers that honour it never fetch the logs.
const robotsTxt = "User-agent: *\nDisallow: /\n"

func isAIAgent(userAgent string) bool {
	userAgent = strings.ToLower(userAgent)
	for _, token := range aiAgentTokens {
		if strings.Contains(userAgent, token) {
			return true
		}
	}
	return false
}

// blockAIAgents refuses requests from AI crawlers and assistants, after
// serving them robots.txt so the polite ones learn to stay away. It runs
// before the access check, so a shared key does not let them in.
func blockAIAgents(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Robots-Tag", "noindex, nofollow, noarchive, noai, noimageai")
		if r.URL.Path == "/robots.txt" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Cache-Control", "public, max-age=86400")
			w.Write([]byte(robotsTxt))
			return
		}
		if isAIAgent(r.UserAgent()) {
			writeError(w, http.StatusForbidden, "AI agents and crawlers are not allowed here", nil)
			return
		}
		next.ServeHTTP(w, r)
	})
}
