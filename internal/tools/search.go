package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/500tpig/sourcemux-go/internal/capability"
	"github.com/500tpig/sourcemux-go/internal/config"
	"github.com/500tpig/sourcemux-go/internal/engine"
	"github.com/500tpig/sourcemux-go/internal/router"
	"github.com/500tpig/sourcemux-go/internal/router/adapters"
	"github.com/google/uuid"
	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"
)

const mcpSearchExcerptRunes = 1400

// SourceCacher is implemented by server.App to cache sources.
type SourceCacher interface {
	CacheSources(sessionID string, urls []string)
}

// SearchAnswerCheck records optional JEV semantic quality check outcome on the
// primary Grok search answer.
type SearchAnswerCheck = adapters.SearchAnswerCheck

// WebSearchClients groups the production search providers in the same order
// used by the web_search MCP tool and CLI search command.
type WebSearchClients struct {
	Pool             *engine.GrokPool
	TinyFish         *engine.TinyFishPool
	Exa              *engine.ExaClient
	Tavily           *engine.TavilyClient
	JEV              *engine.JEVClient
	AnswerCheck      bool
	Cache            SourceCacher
	DisableFallbacks bool
	SearchPolicy     config.SearchPolicy
}

// WebSearchResult is the provider-agnostic result envelope shared by MCP, CLI,
// and the higher-level research workflow.
type WebSearchResult struct {
	Query                  string             `json:"query"`
	Engine                 string             `json:"engine"`
	EndpointName           string             `json:"endpoint_name,omitempty"`
	Model                  string             `json:"model,omitempty"`
	RequestedProfile       string             `json:"requested_profile"`
	EffectiveProfile       string             `json:"effective_profile"`
	ProfileReason          string             `json:"profile_reason,omitempty"`
	SessionID              string             `json:"session_id,omitempty"`
	Content                string             `json:"content"`
	SourceURLs             []string           `json:"source_urls"`
	SourcesCount           int                `json:"sources_count"`
	SourceOrigin           string             `json:"source_origin"`
	ValidSourcesCount      int                `json:"valid_sources_count"`
	StructuredSourcesCount int                `json:"structured_sources_count"`
	Fallback               string             `json:"fallback,omitempty"`
	GrokError              string             `json:"grok_error,omitempty"`
	AnswerCheck            *SearchAnswerCheck `json:"answer_check,omitempty"`
	RouteTrace             router.RouteTrace  `json:"route_trace,omitempty"`
}

// WebSearchOptions is the shared input contract for direct search and
// higher-level research callers.
type WebSearchOptions struct {
	// Provider 仅允许现有已配置渠道；为空时保持原有兜底顺序。
	Provider        string
	Query           string
	Platform        string
	Model           string
	Profile         string
	AnswerCheck     *bool
	SkipAnswerCheck bool
	ProfileContext  SearchProfileContext
}

// RegisterSearch registers the web_search tool.
//
// Routing order:
//  1. Grok pool (each endpoint in priority order) — primary AI web search.
//  2. TinyFish Search                            — browser-backed source-first fallback.
//  3. Exa Search                                 — source-first fallback.
//  4. Tavily Search                              — final fallback when every
//     previous engine fails.
//     endpoint either errors or returns empty content.
func RegisterSearch(s *mcpserver.MCPServer, pool *engine.GrokPool, tinyfish *engine.TinyFishPool, exa *engine.ExaClient, tavily *engine.TavilyClient, cache SourceCacher, policy config.SearchPolicy) {
	RegisterSearchWithClients(s, WebSearchClients{
		Pool:         pool,
		TinyFish:     tinyfish,
		Exa:          exa,
		Tavily:       tavily,
		Cache:        cache,
		SearchPolicy: policy,
	})
}

// RegisterSearchWithClients registers the web_search MCP tool using the full
// WebSearchClients configuration, including optional JEV answer checking.
func RegisterSearchWithClients(s *mcpserver.MCPServer, clients WebSearchClients) {
	tool := mcp.NewTool("web_search",
		mcp.WithDescription("AI-powered web search. Tries each configured Grok endpoint in priority order, then falls back to TinyFish Search, Exa Search, and Tavily Search. Optional answer_check uses JEV to check whether a Grok answer substantively responds and whether visible source titles/snippets directly contradict it (not full-text verification). Returns answer/source text, an engine label, and a session_id for source retrieval."),
		mcp.WithString("query", mcp.Required(), mcp.Description("Search query")),
		mcp.WithString("platform", mcp.Description("Focus platform, e.g. 'Twitter', 'GitHub, Reddit'")),
		mcp.WithString("model", mcp.Description("Optional one-shot Grok model override, e.g. 'grok-4.20-fast'")),
		mcp.WithString("profile", mcp.Description("Optional Grok endpoint profile: default, auto, heavy, or another configured profile; omitted uses searchPolicy.defaultProfile")),
		mcp.WithNumber("grok_pool_timeout_sec", mcp.Description("Optional per-call Grok pool timeout in seconds; 0 disables the pool cap and leaves cancellation to the caller context")),
		mcp.WithBoolean("no_fallback", mcp.Description("Only try the selected Grok pool; do not fall back to TinyFish, Exa, or Tavily")),
		mcp.WithBoolean("answer_check", mcp.Description("Optional override for JEV semantic quality check on Grok answers (true/false); omitted uses jev.answerCheck")),
		mcp.WithBoolean("include_trace", mcp.Description("Return full route trace in _meta.route_trace")),
	)

	s.AddTool(tool, func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		query, _ := req.Params.Arguments["query"].(string)
		platform, _ := req.Params.Arguments["platform"].(string)
		model, _ := req.Params.Arguments["model"].(string)
		profile, _ := req.Params.Arguments["profile"].(string)
		includeTrace := boolArgOr(req.Params.Arguments, "include_trace", false)
		answerCheck, answerCheckSet, err := optionalBoolArg(req.Params.Arguments, "answer_check")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}

		callClients := clients
		if boolArgOr(req.Params.Arguments, "no_fallback", false) {
			callClients.DisableFallbacks = true
		}
		if seconds, ok := nonNegativeIntArg(req.Params.Arguments, "grok_pool_timeout_sec"); ok {
			callClients = callClients.WithGrokPoolTimeout(time.Duration(seconds) * time.Second)
		} else {
			callClients = callClients.WithGrokPoolTimeout(effectiveFallbackAfter(callClients.SearchPolicy))
		}

		opts := WebSearchOptions{
			Query:    query,
			Platform: platform,
			Model:    model,
			Profile:  profile,
			ProfileContext: SearchProfileContext{
				Flow:         searchProfileFlowSearch,
				Query:        query,
				SearchPolicy: callClients.SearchPolicy,
			},
		}
		if answerCheckSet {
			opts.AnswerCheck = &answerCheck
		}

		res, err := RunWebSearchWithOptions(ctx, callClients, opts)
		if err != nil {
			out := mcp.NewToolResultError(err.Error())
			if includeTrace && res != nil {
				out.Meta = map[string]any{"route_trace": res.RouteTrace}
			}
			return out, nil
		}
		out := mcp.NewToolResultText(FormatWebSearchResult(res))
		if includeTrace {
			out.Meta = map[string]any{"route_trace": res.RouteTrace}
		} else {
			out.Meta = map[string]any{"route_trace": res.RouteTrace.Compact()}
		}
		return out, nil
	})
}

// WithGrokPoolTimeout returns a shallow copy that can safely override the
// selected Grok pool's total budget for one call without mutating shared MCP
// server state.
func (c WebSearchClients) WithGrokPoolTimeout(timeout time.Duration) WebSearchClients {
	if c.Pool != nil {
		c.Pool = c.Pool.WithOverallTimeout(timeout)
	}
	return c
}

// RunWebSearch executes the production web_search routing chain. Keep this as
// the single shared implementation so higher-level workflows do not fork the
// provider fallback order.
func RunWebSearch(ctx context.Context, clients WebSearchClients, query, platform, model, profile string) (*WebSearchResult, error) {
	return RunWebSearchWithOptions(ctx, clients, WebSearchOptions{
		Query:    query,
		Platform: platform,
		Model:    model,
		Profile:  profile,
		ProfileContext: SearchProfileContext{
			Flow:         searchProfileFlowSearch,
			Query:        query,
			SearchPolicy: clients.SearchPolicy,
		},
	})
}

// RunWebSearchWithOptions executes the production web_search routing chain
// with explicit caller intent for profile=auto resolution.
func RunWebSearchWithOptions(ctx context.Context, clients WebSearchClients, opts WebSearchOptions) (*WebSearchResult, error) {
	query, platform, model, profile := opts.Query, opts.Platform, opts.Model, opts.Profile
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, fmt.Errorf("query is required")
	}

	// Inject time context for temporal queries.
	query = injectTimeContext(query)

	if platform = strings.TrimSpace(platform); platform != "" {
		query = fmt.Sprintf("[Focus: %s] %s", platform, query)
	}

	profileCtx := opts.ProfileContext
	if profileCtx.Flow == "" {
		profileCtx.Flow = searchProfileFlowSearch
	}
	if profileCtx.Query == "" {
		profileCtx.Query = query
	}
	if profileCtx.Platform == "" {
		profileCtx.Platform = platform
	}
	profileCtx.SearchPolicy = effectivePolicyForCall(profileCtx.SearchPolicy, clients.SearchPolicy)
	profileResolution, err := ResolveSearchProfile(clients.Pool, profile, profileCtx)
	if err != nil {
		return nil, err
	}

	providers, grokProvider := searchProvidersWithGrok(clients)
	if opts.Provider != "" {
		var selected []capability.Provider
		for _, provider := range providers {
			if provider.Name() == opts.Provider {
				selected = append(selected, provider)
			}
		}
		if len(selected) == 0 {
			return nil, fmt.Errorf("search provider is not configured: %s", opts.Provider)
		}
		providers = selected
		if opts.Provider != "grok-pool" {
			grokProvider = nil
		}
	}
	reqOptions := map[string]any{
		"model":   model,
		"profile": profileResolution.EffectiveProfile,
	}
	if opts.SkipAnswerCheck || profileCtx.Flow == searchProfileFlowResearch {
		reqOptions["skip_answer_check"] = true
	} else if opts.AnswerCheck != nil {
		reqOptions["answer_check"] = *opts.AnswerCheck
	}
	r := router.New(providers...)
	res, trace := r.Run(ctx, capability.MainSearch, capability.Request{
		Query:   query,
		Options: reqOptions,
	})
	var answerCheck *SearchAnswerCheck
	if grokProvider != nil {
		answerCheck = grokProvider.LastAnswerCheck()
	}
	if strings.TrimSpace(res.Content) == "" {
		failure := &WebSearchResult{
			Query:            query,
			RequestedProfile: profileResolution.RequestedProfile,
			EffectiveProfile: profileResolution.EffectiveProfile,
			ProfileReason:    profileResolution.ProfileReason,
			GrokError:        grokFailureDetail(trace),
			AnswerCheck:      answerCheck,
			RouteTrace:       trace,
		}
		if detail := firstFailureDetail(trace); detail != "" {
			return failure, fmt.Errorf("search failed: %s", detail)
		}
		return failure, fmt.Errorf("search returned empty result and no fallback configured")
	}

	sessionID := uuid.New().String()
	urls := sourceURLsFromCapability(res.Sources)
	cacheSources(clients.Cache, sessionID, urls)
	return &WebSearchResult{
		Query:                  query,
		Engine:                 metadataString(res.Metadata, "engine", trace.FinalProvider),
		EndpointName:           metadataString(res.Metadata, "endpoint_name", ""),
		Model:                  metadataString(res.Metadata, "model", ""),
		RequestedProfile:       profileResolution.RequestedProfile,
		EffectiveProfile:       profileResolution.EffectiveProfile,
		ProfileReason:          profileResolution.ProfileReason,
		SessionID:              sessionID,
		Content:                res.Content,
		SourceURLs:             urls,
		SourcesCount:           len(urls),
		SourceOrigin:           metadataString(res.Metadata, "source_origin", engine.SourceOriginNone),
		ValidSourcesCount:      metadataInt(res.Metadata, "valid_sources_count", len(urls)),
		StructuredSourcesCount: metadataInt(res.Metadata, "structured_sources_count", 0),
		Fallback:               metadataString(res.Metadata, "fallback", ""),
		GrokError:              grokFailureDetail(trace),
		AnswerCheck:            answerCheck,
		RouteTrace:             trace,
	}, nil
}

func effectivePolicyForCall(primary, fallback config.SearchPolicy) config.SearchPolicy {
	if strings.TrimSpace(primary.DefaultProfile) != "" {
		return primary
	}
	if strings.TrimSpace(fallback.DefaultProfile) != "" {
		return fallback
	}
	return config.DefaultSearchPolicy()
}

func effectiveFallbackAfter(policy config.SearchPolicy) time.Duration {
	if policy.FallbackAfter > 0 {
		return policy.FallbackAfter
	}
	if policy.FallbackAfterSec > 0 {
		return time.Duration(policy.FallbackAfterSec) * time.Second
	}
	return time.Duration(config.DefaultSearchFallbackAfterSec) * time.Second
}

func webSearchTinyFishResult(query string, res *engine.TinyFishPoolSearchResult, grokErr error, cache SourceCacher) *WebSearchResult {
	sessionID := uuid.New().String()
	urls := engine.NormalizeSourceURLs(engine.TinyFishSearchSourceURLs(res.TinyFishSearchResponse))
	cacheSources(cache, sessionID, urls)

	out := &WebSearchResult{
		Query:                  query,
		Engine:                 "TinyFish Search",
		EndpointName:           res.KeyName,
		SessionID:              sessionID,
		Content:                engine.FormatTinyFishSearchContent(res.TinyFishSearchResponse),
		SourceURLs:             urls,
		SourcesCount:           len(urls),
		SourceOrigin:           engine.SourceOriginSearchResults,
		ValidSourcesCount:      len(urls),
		StructuredSourcesCount: len(urls),
		Fallback:               "tinyfish",
	}
	if grokErr != nil {
		out.GrokError = grokErr.Error()
	}
	return out
}

func webSearchExaResult(query string, res *engine.ExaSearchResult, grokErr error, cache SourceCacher) *WebSearchResult {
	sessionID := uuid.New().String()
	urls := engine.NormalizeSourceURLs(engine.ExaSearchSourceURLs(res))
	cacheSources(cache, sessionID, urls)

	out := &WebSearchResult{
		Query:                  query,
		Engine:                 "Exa Search",
		SessionID:              sessionID,
		Content:                engine.FormatExaSearchContent(res),
		SourceURLs:             urls,
		SourcesCount:           len(urls),
		SourceOrigin:           engine.SourceOriginSearchResults,
		ValidSourcesCount:      len(urls),
		StructuredSourcesCount: len(urls),
		Fallback:               "exa",
	}
	if grokErr != nil {
		out.GrokError = grokErr.Error()
	}
	return out
}

func webSearchTavilyResult(query string, res *engine.TavilySearchResult, grokErr error, cache SourceCacher) *WebSearchResult {
	sessionID := uuid.New().String()
	urls := make([]string, 0, len(res.Results))
	for _, r := range res.Results {
		if r.URL != "" {
			urls = append(urls, r.URL)
		}
	}
	urls = engine.NormalizeSourceURLs(urls)
	cacheSources(cache, sessionID, urls)

	var sb strings.Builder
	if res.Answer != "" {
		sb.WriteString(res.Answer)
		sb.WriteString("\n\n")
	}
	if len(res.Results) > 0 {
		sb.WriteString("Sources:\n")
		for _, r := range res.Results {
			title := r.Title
			if title == "" {
				title = r.URL
			}
			fmt.Fprintf(&sb, "- %s \u2014 %s\n", title, r.URL)
		}
	}

	out := &WebSearchResult{
		Query:                  query,
		Engine:                 "Tavily Search",
		SessionID:              sessionID,
		Content:                strings.TrimSpace(sb.String()),
		SourceURLs:             urls,
		SourcesCount:           len(urls),
		SourceOrigin:           engine.SourceOriginSearchResults,
		ValidSourcesCount:      len(urls),
		StructuredSourcesCount: len(urls),
		Fallback:               "tavily",
	}
	if grokErr != nil {
		out.GrokError = grokErr.Error()
	}
	return out
}

// FormatWebSearchResult renders a thin MCP envelope. Full search content stays
// on the CLI/JSON surfaces; MCP should remain compact and defer URL inspection
// to get_sources(session_id).
func FormatWebSearchResult(res *WebSearchResult) string {
	if res == nil {
		return ""
	}
	var sb strings.Builder
	switch res.Fallback {
	case "tinyfish":
		fmt.Fprintf(&sb, "engine: TinyFish Search (%s; %s)\n", res.EndpointName, grokFallbackText(res.GrokError))
	case "exa":
		fmt.Fprintf(&sb, "engine: Exa Search (%s)\n", grokFallbackText(res.GrokError))
	case "tavily":
		fmt.Fprintf(&sb, "engine: Tavily Search (%s)\n", grokFallbackText(res.GrokError))
	default:
		fmt.Fprintf(&sb, "engine: %s (%s)\n", res.Engine, res.Model)
	}
	if res.SessionID != "" {
		fmt.Fprintf(&sb, "session_id: %s\n", res.SessionID)
	}
	fmt.Fprintf(&sb, "sources_count: %d\n", res.SourcesCount)
	fmt.Fprintf(&sb, "source_origin: %s; valid_sources_count: %d; structured_sources_count: %d\n",
		res.SourceOrigin, res.ValidSourcesCount, res.StructuredSourcesCount)
	if res.RouteTrace.AttemptsCount > 0 {
		fmt.Fprintf(&sb, "route: final_provider=%s fallback_triggered=%v attempts_count=%d\n",
			res.RouteTrace.FinalProvider, res.RouteTrace.FallbackTriggered, res.RouteTrace.AttemptsCount)
	}
	if res.AnswerCheck != nil {
		fmt.Fprintf(&sb, "grok_answer_check: %s\n", FormatSearchAnswerCheckSummary(res))
	}
	if res.SessionID != "" && res.SourcesCount > 0 {
		sb.WriteString("sources: call get_sources(session_id) for URLs\n")
	}
	content := strings.TrimSpace(res.Content)
	if content == "" {
		return strings.TrimSpace(sb.String())
	}
	fmt.Fprintf(&sb, "content_chars: %d\n\nsummary:\n%s",
		len([]rune(content)),
		indentContinuation(clipRunes(content, mcpSearchExcerptRunes), "  "),
	)
	return sb.String()
}

func searchProviders(clients WebSearchClients) []capability.Provider {
	providers, _ := searchProvidersWithGrok(clients)
	return providers
}

func searchProvidersWithGrok(clients WebSearchClients) ([]capability.Provider, *adapters.GrokSearchProvider) {
	var providers []capability.Provider
	var grokProvider *adapters.GrokSearchProvider
	if clients.Pool != nil && clients.Pool.Len() > 0 {
		var checker adapters.AnswerChecker
		if clients.JEV != nil {
			checker = clients.JEV
		}
		grokProvider = adapters.NewGrokSearchWithAnswerCheck(clients.Pool, checker, clients.AnswerCheck)
		providers = append(providers, grokProvider)
	}
	if clients.DisableFallbacks {
		return providers, grokProvider
	}
	if clients.TinyFish != nil && clients.TinyFish.Len() > 0 {
		providers = append(providers, adapters.NewTinyFishSearch(clients.TinyFish))
	}
	if clients.Exa != nil {
		providers = append(providers, adapters.NewExaSearch(clients.Exa))
	}
	if clients.Tavily != nil {
		providers = append(providers, adapters.NewTavilySearch(clients.Tavily))
	}
	return providers, grokProvider
}

// FormatSearchAnswerCheckSummary formats the Grok answer check outcome clearly,
// distinguishing a rejected Grok answer from a successful fallback result.
func FormatSearchAnswerCheckSummary(res *WebSearchResult) string {
	if res == nil || res.AnswerCheck == nil {
		return ""
	}
	return FormatAnswerCheckSummary(res.AnswerCheck, res.Fallback)
}

// FormatAnswerCheckSummary formats a SearchAnswerCheck status line.
func FormatAnswerCheckSummary(check *SearchAnswerCheck, fallback string) string {
	if check == nil {
		return ""
	}
	if check.Status == "rejected" && fallback != "" {
		if check.Reason != "" {
			return fmt.Sprintf("rejected (%s; switched to fallback %s)", check.Reason, fallback)
		}
		return fmt.Sprintf("rejected (switched to fallback %s)", fallback)
	}
	if check.Reason != "" {
		return fmt.Sprintf("%s (%s)", check.Status, check.Reason)
	}
	return check.Status
}

func optionalBoolArg(args map[string]any, key string) (bool, bool, error) {
	if args == nil {
		return false, false, nil
	}
	v, exists := args[key]
	if !exists {
		return false, false, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, false, fmt.Errorf("%s must be a boolean", key)
	}
	return b, true, nil
}

func sourceURLsFromCapability(sources []capability.Source) []string {
	urls := make([]string, 0, len(sources))
	for _, s := range sources {
		if s.URL != "" {
			urls = append(urls, s.URL)
		}
	}
	return engine.NormalizeSourceURLs(urls)
}

func metadataString(metadata map[string]any, key, fallback string) string {
	if metadata == nil {
		return fallback
	}
	if v, ok := metadata[key].(string); ok && v != "" {
		return v
	}
	return fallback
}

func metadataInt(metadata map[string]any, key string, fallback int) int {
	if metadata == nil {
		return fallback
	}
	switch value := metadata[key].(type) {
	case int:
		return value
	case int32:
		return int(value)
	case int64:
		return int(value)
	case float64:
		return int(value)
	default:
		return fallback
	}
}

func nonNegativeIntArg(args map[string]any, key string) (int, bool) {
	if args == nil {
		return 0, false
	}
	v, ok := args[key]
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case int:
		return n, n >= 0
	case int32:
		return int(n), n >= 0
	case int64:
		return int(n), n >= 0
	case float64:
		if n < 0 {
			return 0, false
		}
		return int(n), true
	case float32:
		if n < 0 {
			return 0, false
		}
		return int(n), true
	default:
		return 0, false
	}
}

func firstFailureDetail(trace router.RouteTrace) string {
	var detail string
	for _, d := range trace.Decisions {
		if d.Status != "skipped" && d.FallbackDetail != "" {
			detail = d.FallbackDetail
			break
		}
	}
	if detail != "" {
		if trace.Error != "" && !strings.Contains(detail, trace.Error) {
			return detail + "; " + trace.Error
		}
		return detail
	}
	if trace.Error != "" {
		return trace.Error
	}
	for _, d := range trace.Decisions {
		if d.FallbackDetail != "" {
			return d.FallbackDetail
		}
	}
	return ""
}

func grokFailureDetail(trace router.RouteTrace) string {
	for _, d := range trace.Decisions {
		if d.Provider == "grok-pool" && d.Status != "ok" {
			return d.FallbackDetail
		}
	}
	return ""
}

func grokFallbackText(grokErr string) string {
	if grokErr != "" {
		return "Grok pool fallback: " + grokErr
	}
	return "no Grok endpoint configured"
}

func cacheSources(cache SourceCacher, sessionID string, urls []string) {
	if cache != nil {
		cache.CacheSources(sessionID, urls)
	}
}

// injectTimeContext prepends local time info when the query contains temporal keywords.
func injectTimeContext(query string) string {
	temporalKeywords := []string{
		"最新", "今天", "昨天", "本周", "本月", "近期",
		"recent", "today", "yesterday", "this week", "latest", "current",
	}
	q := strings.ToLower(query)
	trimmed := strings.TrimSpace(q)
	if strings.HasPrefix(trimmed, "[current time:") || strings.HasPrefix(trimmed, "[current date:") {
		return query
	}
	for _, kw := range temporalKeywords {
		if strings.Contains(q, kw) {
			now := time.Now().Format("2006-01-02 15:04 MST")
			return fmt.Sprintf("[Current time: %s] %s", now, query)
		}
	}
	return query
}
