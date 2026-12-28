package harnessprofile

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// namedRoute is one route as its harness's release has it, each field its names
// apart by a space: where its calls go, the places and endpoints other programs
// read too, what signs them in by itself, and what only an address or the agent's
// switch makes a sign-in, with the one of them that skips signing and its value
// where the harness takes one alone. Its regional service is its variable, name and
// what it goes before.
type namedRoute struct{ address, endpoint, regional, place, signs, maySign, skip string }

// namedRoutes is every name of every route, KEPT BY HAND as read from each
// harness's release, under the route it belongs to there. It is no copy to
// regenerate: a name the table loses, or holds in another route, is red here.
var namedRoutes = map[string]map[string]namedRoute{
	// 2.1.356's binary; ANTHROPIC_BEDROCK_REGION is 2.1.330's alone.
	"claude-code": {
		"anthropic": {
			address: "ANTHROPIC_BASE_URL",
			signs:   "ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN CLAUDE_CODE_OAUTH_TOKEN",
			maySign: "ANTHROPIC_CUSTOM_HEADERS ANTHROPIC_PROFILE ANTHROPIC_FEDERATION_RULE_ID ANTHROPIC_IDENTITY_TOKEN ANTHROPIC_IDENTITY_TOKEN_FILE",
		},
		"gateway": {address: "ANTHROPIC_BASE_URL", maySign: "ANTHROPIC_CUSTOM_HEADERS"},
		"bedrock": {
			address:  "ANTHROPIC_BEDROCK_BASE_URL",
			endpoint: "AWS_ENDPOINT_URL AWS_ENDPOINT_URL_BEDROCK AWS_ENDPOINT_URL_STS",
			regional: "AWS_ENDPOINT_URL_BEDROCK bedrock AWS_ENDPOINT_URL AWS_ENDPOINT_URL_STS AWS_CONFIG_FILE AWS_SHARED_CREDENTIALS_FILE AWS_PROFILE",
			place:    "AWS_REGION AWS_DEFAULT_REGION AWS_PROFILE ANTHROPIC_BEDROCK_REGION ANTHROPIC_SMALL_FAST_MODEL_AWS_REGION AWS_ENDPOINT_URL_BEDROCK_RUNTIME",
			signs:    "AWS_BEARER_TOKEN_BEDROCK",
			maySign:  "AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN CLAUDE_CODE_SKIP_BEDROCK_AUTH ANTHROPIC_CUSTOM_HEADERS",
			skip:     "CLAUDE_CODE_SKIP_BEDROCK_AUTH",
		},
		"mantle": {
			address: "ANTHROPIC_BEDROCK_MANTLE_BASE_URL",
			place:   "AWS_REGION AWS_DEFAULT_REGION AWS_PROFILE ANTHROPIC_BEDROCK_REGION ANTHROPIC_SMALL_FAST_MODEL_AWS_REGION",
			signs:   "AWS_BEARER_TOKEN_BEDROCK",
			maySign: "AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN CLAUDE_CODE_SKIP_MANTLE_AUTH ANTHROPIC_CUSTOM_HEADERS",
			skip:    "CLAUDE_CODE_SKIP_MANTLE_AUTH",
		},
		"aws": {
			address: "ANTHROPIC_AWS_BASE_URL",
			place:   "AWS_REGION AWS_DEFAULT_REGION AWS_PROFILE ANTHROPIC_AWS_WORKSPACE_ID",
			signs:   "ANTHROPIC_AWS_API_KEY",
			maySign: "AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN CLAUDE_CODE_SKIP_ANTHROPIC_AWS_AUTH ANTHROPIC_CUSTOM_HEADERS",
			skip:    "CLAUDE_CODE_SKIP_ANTHROPIC_AWS_AUTH",
		},
		"vertex": {
			address: "ANTHROPIC_VERTEX_BASE_URL",
			place:   "ANTHROPIC_VERTEX_PROJECT_ID CLOUD_ML_REGION VERTEX_REGION_CLAUDE_*",
			maySign: "GOOGLE_APPLICATION_CREDENTIALS CLAUDE_CODE_SKIP_VERTEX_AUTH ANTHROPIC_CUSTOM_HEADERS",
			skip:    "CLAUDE_CODE_SKIP_VERTEX_AUTH",
		},
		"google-cloud": {
			address: "ANTHROPIC_GOOGLE_CLOUD_BASE_URL",
			place:   "ANTHROPIC_GOOGLE_CLOUD_PROJECT ANTHROPIC_GOOGLE_CLOUD_LOCATION ANTHROPIC_GOOGLE_CLOUD_WORKSPACE_ID",
			maySign: "GOOGLE_APPLICATION_CREDENTIALS CLAUDE_CODE_SKIP_ANTHROPIC_GOOGLE_CLOUD_AUTH ANTHROPIC_CUSTOM_HEADERS",
			skip:    "CLAUDE_CODE_SKIP_ANTHROPIC_GOOGLE_CLOUD_AUTH",
		},
		"foundry": {
			address: "ANTHROPIC_FOUNDRY_BASE_URL ANTHROPIC_FOUNDRY_RESOURCE",
			signs:   "ANTHROPIC_FOUNDRY_API_KEY ANTHROPIC_FOUNDRY_AUTH_TOKEN",
			maySign: "CLAUDE_CODE_SKIP_FOUNDRY_AUTH ANTHROPIC_CUSTOM_HEADERS",
			skip:    "CLAUDE_CODE_SKIP_FOUNDRY_AUTH",
		},
	},
	// 0.180.0's binary.
	"codex": {
		"openai": {
			address: "CODEX_REFRESH_TOKEN_URL_OVERRIDE CODEX_REVOKE_TOKEN_URL_OVERRIDE CODEX_AUTHAPI_BASE_URL CODEX_AGENT_IDENTITY_AUTHAPI_BASE_URL",
			signs:   "CODEX_API_KEY CODEX_ACCESS_TOKEN OPENAI_FEDERATION_RULE_ID OPENAI_IDENTITY_TOKEN_FILE OPENAI_IDENTITY_TOKEN_SOURCE OPENAI_SPIFFE_AUDIENCE OPENAI_SPIFFE_ID",
			maySign: "OPENAI_WORKLOAD_IDENTITY_CONTEXT",
		},
	},
	// 0.28.4's bundle.
	"qwen-code": {
		"openai": {address: "OPENAI_BASE_URL", signs: "OPENAI_API_KEY"},
	},
	// 2.3.2's provider plugins and catalogue.
	"opencode": {
		"anthropic":      {signs: "ANTHROPIC_API_KEY"},
		"openai":         {signs: "OPENAI_API_KEY"},
		"google":         {signs: "GOOGLE_API_KEY GOOGLE_GENERATIVE_AI_API_KEY GEMINI_API_KEY"},
		"openrouter":     {signs: "OPENROUTER_API_KEY"},
		"xai":            {signs: "XAI_API_KEY"},
		"groq":           {signs: "GROQ_API_KEY"},
		"mistral":        {signs: "MISTRAL_API_KEY"},
		"deepseek":       {signs: "DEEPSEEK_API_KEY"},
		"zai":            {signs: "ZHIPU_API_KEY"},
		"moonshotai":     {signs: "MOONSHOT_API_KEY"},
		"minimax":        {signs: "MINIMAX_API_KEY"},
		"alibaba":        {signs: "DASHSCOPE_API_KEY"},
		"opencode":       {signs: "OPENCODE_API_KEY"},
		"opencode-go":    {signs: "OPENCODE_API_KEY"},
		"github-copilot": {signs: "COPILOT_GITHUB_TOKEN"},
		"azure": {
			address: "AZURE_RESOURCE_NAME AZURE_COGNITIVE_SERVICES_RESOURCE_NAME",
			signs:   "AZURE_API_KEY AZURE_COGNITIVE_SERVICES_API_KEY",
		},
		"azure-cognitive-services": {
			address: "AZURE_RESOURCE_NAME AZURE_COGNITIVE_SERVICES_RESOURCE_NAME",
			signs:   "AZURE_API_KEY AZURE_COGNITIVE_SERVICES_API_KEY",
		},
		"amazon-bedrock": {
			place:   "AWS_REGION AWS_DEFAULT_REGION AWS_PROFILE AWS_CONFIG_FILE",
			signs:   "AWS_BEARER_TOKEN_BEDROCK",
			maySign: "AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN",
		},
		"google-vertex": {
			address: "GOOGLE_VERTEX_PROJECT GOOGLE_VERTEX_LOCATION VERTEX_LOCATION",
			place:   "GOOGLE_CLOUD_PROJECT GCP_PROJECT GCLOUD_PROJECT GOOGLE_CLOUD_LOCATION",
			signs:   "GOOGLE_VERTEX_API_KEY",
			maySign: "GOOGLE_APPLICATION_CREDENTIALS",
		},
		"google-vertex-anthropic": {
			address: "GOOGLE_VERTEX_PROJECT GOOGLE_VERTEX_LOCATION VERTEX_LOCATION",
			place:   "GOOGLE_CLOUD_PROJECT GCP_PROJECT GCLOUD_PROJECT GOOGLE_CLOUD_LOCATION",
			signs:   "GOOGLE_VERTEX_API_KEY",
			maySign: "GOOGLE_APPLICATION_CREDENTIALS",
		},
		"cloudflare-workers-ai": {
			place: "CLOUDFLARE_ACCOUNT_ID",
			signs: "CLOUDFLARE_API_KEY CLOUDFLARE_WORKERS_AI_TOKEN CLOUDFLARE_API_TOKEN",
		},
		"cloudflare-ai-gateway": {place: "CLOUDFLARE_ACCOUNT_ID CLOUDFLARE_GATEWAY_ID", signs: "CLOUDFLARE_API_TOKEN"},
		"databricks":            {place: "DATABRICKS_HOST", signs: "DATABRICKS_TOKEN"},
		"snowflake-cortex":      {place: "SNOWFLAKE_ACCOUNT", signs: "SNOWFLAKE_CORTEX_TOKEN SNOWFLAKE_CORTEX_PAT"},
		"neon":                  {address: "NEON_AI_GATEWAY_BASE_URL", signs: "NEON_AI_GATEWAY_TOKEN"},
		"claude-agent":          {endpoint: "ANTHROPIC_BASE_URL", signs: "ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN CLAUDE_CODE_OAUTH_TOKEN"},
		"gitlab":                {place: "GITLAB_INSTANCE_URL", signs: "GITLAB_TOKEN"},
	},
	// `copilot help environment`, 1.0.129, and two API addresses that help leaves out, measured.
	"copilot": {
		"github": {address: "COPILOT_GH_HOST GH_HOST COPILOT_API_URL COPILOT_DEBUG_GITHUB_API_URL", signs: "COPILOT_GITHUB_TOKEN GH_TOKEN GITHUB_TOKEN"},
		"provider": {
			address: "COPILOT_PROVIDERS_CONFIG COPILOT_PROVIDER_BASE_URL COPILOT_PROVIDER_TYPE COPILOT_PROVIDER_WIRE_API",
			signs:   "COPILOT_PROVIDER_API_KEY COPILOT_PROVIDER_API_KEY_COMMAND COPILOT_PROVIDER_BEARER_TOKEN",
			maySign: "COPILOT_PROVIDER_HEADERS",
		},
	},
	// 2.0.15's binary.
	"grok": {
		"xai": {
			address: "GROK_XAI_API_BASE_URL GROK_MODELS_BASE_URL CURSOR_API_ENDPOINT",
			signs:   "XAI_API_KEY GROK_CODE_XAI_API_KEY GROK_AUTH_PROVIDER_COMMAND",
		},
	},
	// 1.4.25, measured.
	"muse-code": {
		"meta": {signs: "META_API_KEY"},
	},
	// 2.7.2's bundle.
	"kimi-code": {
		"kimi": {
			address: "KIMI_MODEL_BASE_URL KIMI_MODEL_PROVIDER_TYPE KIMI_CODE_BASE_URL KIMI_BASE_URL KIMI_CODE_OAUTH_HOST KIMI_OAUTH_HOST OPENAI_BASE_URL ANTHROPIC_BASE_URL",
			signs:   "KIMI_MODEL_API_KEY KIMI_API_KEY",
			maySign: "KIMI_CODE_CUSTOM_HEADERS",
		},
	},
	// 0.23.3's PROVIDER_REGISTRY and provider plugins.
	"hermes": {
		"openai-api":     {address: "OPENAI_BASE_URL", signs: "OPENAI_API_KEY"},
		"openrouter":     {address: "OPENROUTER_BASE_URL", signs: "OPENROUTER_API_KEY", maySign: "OPENAI_API_KEY"},
		"custom":         {address: "CUSTOM_BASE_URL", maySign: "OPENAI_API_KEY OPENROUTER_API_KEY OLLAMA_API_KEY"},
		"anthropic":      {address: "ANTHROPIC_BASE_URL", signs: "ANTHROPIC_TOKEN CLAUDE_CODE_OAUTH_TOKEN ANTHROPIC_API_KEY"},
		"gemini":         {address: "GEMINI_BASE_URL", signs: "GOOGLE_API_KEY GEMINI_API_KEY"},
		"zai":            {address: "GLM_BASE_URL", signs: "GLM_API_KEY ZAI_API_KEY Z_AI_API_KEY"},
		"kimi-coding":    {address: "KIMI_BASE_URL", signs: "KIMI_API_KEY KIMI_CODING_API_KEY"},
		"kimi-coding-cn": {signs: "KIMI_CN_API_KEY"},
		"stepfun":        {address: "STEPFUN_BASE_URL", signs: "STEPFUN_API_KEY"},
		"arcee":          {address: "ARCEE_BASE_URL", signs: "ARCEEAI_API_KEY"},
		"gmi":            {address: "GMI_BASE_URL", signs: "GMI_API_KEY"},
		"actual":         {address: "ACTUAL_BASE_URL", signs: "ACTUAL_API_KEY"},
		"minimax":        {address: "MINIMAX_BASE_URL", signs: "MINIMAX_API_KEY"},
		"minimax-cn":     {address: "MINIMAX_CN_BASE_URL", signs: "MINIMAX_CN_API_KEY"},
		"alibaba":        {address: "DASHSCOPE_BASE_URL", signs: "DASHSCOPE_API_KEY"},
		"alibaba-cn":     {address: "DASHSCOPE_CN_BASE_URL", signs: "DASHSCOPE_API_KEY"},
		"alibaba-coding-plan": {
			address: "ALIBABA_CODING_PLAN_BASE_URL",
			signs:   "ALIBABA_CODING_PLAN_API_KEY DASHSCOPE_API_KEY",
		},
		"alibaba-coding-plan-cn": {
			address: "ALIBABA_CODING_PLAN_CN_BASE_URL",
			signs:   "ALIBABA_CODING_PLAN_CN_API_KEY ALIBABA_CODING_PLAN_API_KEY DASHSCOPE_API_KEY",
		},
		"alibaba-token-plan": {address: "ALIBABA_TOKEN_PLAN_BASE_URL", signs: "ALIBABA_TOKEN_PLAN_API_KEY"},
		"alibaba-token-plan-cn": {
			address: "ALIBABA_TOKEN_PLAN_CN_BASE_URL",
			signs:   "ALIBABA_TOKEN_PLAN_CN_API_KEY ALIBABA_TOKEN_PLAN_API_KEY",
		},
		"deepseek":              {address: "DEEPSEEK_BASE_URL", signs: "DEEPSEEK_API_KEY"},
		"xai":                   {address: "XAI_BASE_URL HERMES_XAI_BASE_URL", signs: "XAI_API_KEY"},
		"nvidia":                {address: "NVIDIA_BASE_URL", signs: "NVIDIA_API_KEY"},
		"ai-gateway":            {address: "AI_GATEWAY_BASE_URL", signs: "AI_GATEWAY_API_KEY"},
		"opencode-zen":          {address: "OPENCODE_ZEN_BASE_URL", signs: "OPENCODE_ZEN_API_KEY"},
		"opencode-go":           {address: "OPENCODE_GO_BASE_URL", signs: "OPENCODE_GO_API_KEY"},
		"kilocode":              {address: "KILOCODE_BASE_URL", signs: "KILOCODE_API_KEY"},
		"huggingface":           {address: "HF_BASE_URL", signs: "HF_TOKEN"},
		"xiaomi":                {address: "XIAOMI_BASE_URL", signs: "XIAOMI_API_KEY"},
		"tencent-tokenhub":      {address: "TOKENHUB_BASE_URL", signs: "TOKENHUB_API_KEY"},
		"tencent-tokenplan":     {address: "TOKENPLAN_BASE_URL", signs: "TOKENPLAN_API_KEY"},
		"ollama-cloud":          {address: "OLLAMA_BASE_URL OLLAMA_HOST", signs: "OLLAMA_API_KEY"},
		"lmstudio":              {address: "LM_BASE_URL", signs: "LM_API_KEY"},
		"commandcode":           {address: "COMMANDCODE_BASE_URL", signs: "COMMANDCODE_API_KEY"},
		"commandcode-anthropic": {address: "COMMANDCODE_ANTHROPIC_BASE_URL", signs: "COMMANDCODE_API_KEY"},
		"deepinfra":             {address: "DEEPINFRA_BASE_URL", signs: "DEEPINFRA_API_KEY"},
		"fireworks":             {signs: "FIREWORKS_API_KEY"},
		"meta-ai":               {address: "META_BASE_URL", signs: "MODEL_API_KEY META_API_KEY META_MODEL_API_KEY"},
		"nebius-token-factory":  {address: "NEBIUS_BASE_URL", signs: "NEBIUS_API_KEY NEBIUS_TOKEN_FACTORY_API_KEY"},
		"novita":                {address: "NOVITA_BASE_URL", signs: "NOVITA_API_KEY"},
		"router":                {address: "RAMP_ROUTER_BASE_URL", signs: "RAMP_ROUTER_API_KEY ROUTER_API_KEY"},
		"upstage":               {address: "UPSTAGE_BASE_URL", signs: "UPSTAGE_API_KEY"},
		"nous":                  {address: "NOUS_INFERENCE_BASE_URL NOUS_PORTAL_BASE_URL HERMES_PORTAL_BASE_URL CONNECTOR_GATEWAY_URL TOOL_GATEWAY_URL BROWSER_USE_GATEWAY_URL FAL_QUEUE_GATEWAY_URL FIRECRAWL_GATEWAY_URL KREA_GATEWAY_URL MODAL_GATEWAY_URL OPENAI_AUDIO_GATEWAY_URL PERPLEXITY_GATEWAY_URL TOOL_GATEWAY_DOMAIN", signs: "NOUS_API_KEY"},
		"openai-codex":          {address: "HERMES_CODEX_BASE_URL"},
		"qwen-oauth":            {address: "HERMES_QWEN_BASE_URL", signs: "QWEN_API_KEY"},
		"bedrock": {
			address:  "BEDROCK_BASE_URL AWS_BEDROCK_BASE_URL ANTHROPIC_BEDROCK_BASE_URL ANTHROPIC_BEDROCK_MANTLE_BASE_URL",
			endpoint: "AWS_ENDPOINT_URL AWS_ENDPOINT_URL_BEDROCK AWS_ENDPOINT_URL_BEDROCK_RUNTIME",
			place:    "AWS_REGION AWS_DEFAULT_REGION AWS_PROFILE AWS_DEFAULT_PROFILE AWS_CONFIG_FILE",
			signs:    "AWS_BEARER_TOKEN_BEDROCK",
			maySign:  "AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN",
		},
		"vertex": {
			address: "ANTHROPIC_VERTEX_BASE_URL ANTHROPIC_GOOGLE_CLOUD_BASE_URL VERTEX_PROJECT_ID VERTEX_REGION",
			place:   "GOOGLE_CLOUD_PROJECT GCLOUD_PROJECT",
			signs:   "VERTEX_CREDENTIALS_PATH",
			maySign: "GOOGLE_APPLICATION_CREDENTIALS",
		},
		"azure-foundry": {
			address: "AZURE_FOUNDRY_BASE_URL AZURE_OPENAI_ENDPOINT ANTHROPIC_FOUNDRY_BASE_URL",
			signs:   "AZURE_FOUNDRY_API_KEY AZURE_OPENAI_API_KEY AZURE_ANTHROPIC_KEY ANTHROPIC_FOUNDRY_API_KEY",
		},
	},
	// 1.6.0's getApiKeyEnvVars and provider modules.
	"pi": {
		"anthropic": {
			signs:   "ANTHROPIC_API_KEY ANTHROPIC_OAUTH_TOKEN ANTHROPIC_AUTH_TOKEN ANTHROPIC_FEDERATION_RULE_ID ANTHROPIC_IDENTITY_TOKEN_FILE",
			maySign: "ANTHROPIC_ORGANIZATION_ID ANTHROPIC_SERVICE_ACCOUNT_ID ANTHROPIC_WORKSPACE_ID",
		},
		"openai":     {signs: "OPENAI_API_KEY"},
		"google":     {signs: "GEMINI_API_KEY"},
		"openrouter": {signs: "OPENROUTER_API_KEY"},
		"azure":      {address: "AZURE_OPENAI_BASE_URL AZURE_OPENAI_RESOURCE_NAME", signs: "AZURE_OPENAI_API_KEY"},
		"amazon-bedrock": {
			endpoint: "AWS_ENDPOINT_URL AWS_ENDPOINT_URL_BEDROCK_RUNTIME",
			place:    "AWS_REGION AWS_DEFAULT_REGION AWS_PROFILE AWS_CONFIG_FILE",
			signs:    "AWS_BEARER_TOKEN_BEDROCK",
			maySign:  "AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN AWS_BEDROCK_SKIP_AUTH",
			skip:     "AWS_BEDROCK_SKIP_AUTH 1",
		},
		"google-vertex": {
			endpoint: "GOOGLE_VERTEX_BASE_URL",
			place:    "GOOGLE_CLOUD_PROJECT GCLOUD_PROJECT GOOGLE_CLOUD_LOCATION",
			signs:    "GOOGLE_CLOUD_API_KEY",
			maySign:  "GOOGLE_APPLICATION_CREDENTIALS",
		},
		"cloudflare-workers-ai":         {place: "CLOUDFLARE_ACCOUNT_ID", signs: "CLOUDFLARE_API_KEY"},
		"cloudflare-ai-gateway":         {place: "CLOUDFLARE_ACCOUNT_ID CLOUDFLARE_GATEWAY_ID", signs: "CLOUDFLARE_API_KEY"},
		"kimi-coding":                   {address: "KIMI_CODE_OAUTH_HOST KIMI_OAUTH_HOST", signs: "KIMI_API_KEY"},
		"github-copilot":                {signs: "COPILOT_GITHUB_TOKEN"},
		"ant-ling":                      {signs: "ANT_LING_API_KEY"},
		"qwen-token-plan":               {signs: "QWEN_TOKEN_PLAN_TEAM_API_KEY QWEN_TOKEN_PLAN_API_KEY"},
		"qwen-token-plan-cn":            {signs: "QWEN_TOKEN_PLAN_TEAM_CN_API_KEY QWEN_TOKEN_PLAN_CN_API_KEY"},
		"qwen-token-plan-individual":    {signs: "QWEN_TOKEN_PLAN_INDIVIDUAL_API_KEY QWEN_TOKEN_PLAN_API_KEY"},
		"qwen-token-plan-individual-cn": {signs: "QWEN_TOKEN_PLAN_INDIVIDUAL_CN_API_KEY QWEN_TOKEN_PLAN_CN_API_KEY"},
		"nvidia":                        {signs: "NVIDIA_API_KEY"},
		"deepseek":                      {signs: "DEEPSEEK_API_KEY"},
		"groq":                          {signs: "GROQ_API_KEY"},
		"cerebras":                      {signs: "CEREBRAS_API_KEY"},
		"xai":                           {signs: "XAI_API_KEY"},
		"typesafe":                      {signs: "TYPESAFE_API_KEY"},
		"radius":                        {signs: "RADIUS_API_KEY"},
		"vercel-ai-gateway":             {signs: "AI_GATEWAY_API_KEY"},
		"zai":                           {signs: "ZAI_API_KEY"},
		"zai-coding-cn":                 {signs: "ZAI_CODING_CN_API_KEY"},
		"mistral":                       {signs: "MISTRAL_API_KEY"},
		"minimax":                       {signs: "MINIMAX_API_KEY"},
		"minimax-cn":                    {signs: "MINIMAX_CN_API_KEY"},
		"moonshotai":                    {signs: "MOONSHOT_API_KEY"},
		"moonshotai-cn":                 {signs: "MOONSHOT_API_KEY"},
		"huggingface":                   {signs: "HF_TOKEN"},
		"fireworks":                     {signs: "FIREWORKS_API_KEY"},
		"together":                      {signs: "TOGETHER_API_KEY"},
		"baseten":                       {signs: "BASETEN_API_KEY"},
		"opencode":                      {signs: "OPENCODE_API_KEY"},
		"opencode-go":                   {signs: "OPENCODE_API_KEY"},
		"meta":                          {signs: "META_API_KEY"},
		"xiaomi":                        {signs: "XIAOMI_API_KEY"},
		"xiaomi-token-plan-cn":          {signs: "XIAOMI_TOKEN_PLAN_CN_API_KEY"},
		"xiaomi-token-plan-ams":         {signs: "XIAOMI_TOKEN_PLAN_AMS_API_KEY"},
		"xiaomi-token-plan-sgp":         {signs: "XIAOMI_TOKEN_PLAN_SGP_API_KEY"},
		"llama.cpp":                     {address: "LLAMA_BASE_URL", signs: "LLAMA_API_KEY"},
		"openai-codex":                  {}, // a kept sign-in alone
	},
	// 1.5.30, measured.
	"antigravity-cli": {
		"gemini": {address: "GOOGLE_GEMINI_BASE_URL", signs: "GEMINI_API_KEY"},
		"adc":    {address: "GOOGLE_GEMINI_BASE_URL", place: "GOOGLE_CLOUD_PROJECT", signs: "GOOGLE_APPLICATION_CREDENTIALS"},
	},
}

// EVERY NAME IS IN THE ROUTE ITS HARNESS READS IT FOR. A name in several routes is
// held in each, since one route's address decides whose sign-in goes there.
//
// Mutations, each red: drop a name from one route of a profile's table; move it
// to another; leave a harness with a runner without a table.
func TestEveryRouteHoldsTheNamesItsReleaseReads(t *testing.T) {
	t.Parallel()
	if got, want := slices.Sorted(maps.Keys(namedRoutes)), slices.Sorted(slices.Values(ExecutorRunners())); !slices.Equal(got, want) {
		t.Errorf("the names are kept for %v, want every harness with a runner, %v", got, want)
	}
	for harness, routes := range namedRoutes {
		profile := mustBuiltin(t, harness)
		held := map[string]namedRoute{}
		for _, r := range profile.SignInRoutes {
			regional := ""
			if at := r.Regional; at != nil {
				regional = strings.Join(append([]string{at.Variable, at.Service}, at.Over...), " ")
			}
			held[r.ID] = namedRoute{address: strings.Join(r.Address, " "), endpoint: strings.Join(r.Endpoint, " "),
				regional: regional, place: strings.Join(r.Place, " "), signs: strings.Join(r.Signs, " "), maySign: strings.Join(r.MaySign, " "),
				skip: strings.TrimSpace(r.Skip + " " + r.SkipValue)}
		}
		for id := range maps.Keys(held) {
			if _, named := routes[id]; !named {
				t.Errorf("%s: the table has a route %s that no release is recorded for", harness, id)
			}
		}
		for id, want := range routes {
			if got := held[id]; got != want {
				t.Errorf("%s: route %s holds\n%+v\nand its release reads\n%+v", harness, id, got, want)
			}
		}
	}
}
