package ai

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/2found/2ai/core/ai/protocol"
)

// Devin (Cognition SWE / Codeium Cascade) speaks a Connect-RPC protobuf surface
// at server.codeium.com, not an OpenAI-shaped wire. This file holds the wire
// constants, model listing and uid resolution; the stream producer itself
// lives in devin_native.go.
const (
	// DevinDefaultBaseURL is the Cascade origin used when a provider row sets none.
	DevinDefaultBaseURL = "https://server.codeium.com"

	devinSessionPrefix      = "devin-session-token$"
	devinChatPath           = "/exa.api_server_pb.ApiServerService/GetChatMessage"
	devinAssignModelPath    = "/exa.api_server_pb.ApiServerService/AssignModel"
	devinAuthPath           = "/exa.auth_pb.AuthService/GetUserJwt"
	devinCLIModelsPath      = "/exa.api_server_pb.ApiServerService/GetCliModelConfigs"
	devinModelRouterID      = "adaptive"
	devinCacheTypeEphemeral = 1
	devinRequestTypeCascade = 5
	devinPlannerDefault     = 1
	devinSourceUser         = 1
	devinSourceSystem       = 2
	devinSourceTool         = 4
	devinDefaultMaxTokens   = 64000
	devinDefaultTemperature = 0.4
)

var devinStopPatterns = []string{"<|user|>", "<|bot|>", "<|context_request|>", "<|endoftext|>", "<|end_of_turn|>"}

func devinNormalizeSessionToken(token string) string {
	token = strings.TrimSpace(token)
	if token == "" || strings.HasPrefix(token, devinSessionPrefix) {
		return token
	}
	return devinSessionPrefix + token
}

// --- model listing and uid resolution ---

type devinCatalogEntry struct {
	uid        string
	label      string
	disabled   bool
	images     bool
	contextMax int64
	maxTokens  int64
	family     *devinFamilyMetadata
	isDefault  bool
}

// devinCatalogCache memoizes catalog entries per (base URL, session token).
// More than one slot is needed: the account pool rotates sessions, and a
// single slot would bounce the entry on every other turn.
var devinCatalogCache = struct {
	sync.Mutex
	entries map[string]devinCatalogCached
}{entries: map[string]devinCatalogCached{}}

type devinCatalogCached struct {
	expires time.Time
	entries []devinCatalogEntry
}

const (
	devinCatalogTTL      = 10 * time.Minute
	devinCatalogCacheMax = 8
)

// devinFetchCatalog calls GetCliModelConfigs and returns the decoded configs.
// The result is cached per (base URL, session token) for a short window so a
// run does not pay a discovery round-trip on every turn.
func devinFetchCatalog(ctx context.Context, client HTTPDoer, base, session string) ([]devinCatalogEntry, error) {
	if client == nil {
		client = defaultHTTP()
	}
	key := base + "\x00" + session
	devinCatalogCache.Lock()
	if cached, ok := devinCatalogCache.entries[key]; ok && time.Now().Before(cached.expires) && cached.entries != nil {
		entries := cached.entries
		devinCatalogCache.Unlock()
		return entries, nil
	}
	devinCatalogCache.Unlock()

	metadata := devinCLIIdentity()
	metadata.apiKey = devinNormalizeSessionToken(session)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, base+devinCLIModelsPath,
		bytes.NewReader(devinEncodeGetCliModelConfigsRequest(metadata)))
	if err != nil {
		return nil, err
	}
	request.Header.Set("content-type", "application/proto")
	request.Header.Set("connect-protocol-version", "1")
	request.Header.Set("accept", "*/*")
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode/100 != 2 {
		return nil, &protocol.ProviderError{Provider: VendorDevin, Status: response.StatusCode,
			Message: strings.TrimSpace(string(raw))}
	}
	configs, err := devinDecodeCliModelConfigs(raw)
	if err != nil {
		return nil, err
	}
	entries := make([]devinCatalogEntry, 0, len(configs))
	for _, config := range configs {
		uid := strings.TrimSpace(config.modelUID)
		if uid == "" {
			continue
		}
		entries = append(entries, devinCatalogEntry{
			uid: uid, label: strings.TrimSpace(config.label), disabled: config.disabled,
			images: config.supportsImages, contextMax: config.maxTokens, maxTokens: config.maxTokens,
			family: config.family, isDefault: config.isDefaultModelInFamily,
		})
	}
	// An empty catalog means the endpoint is mid-deploy or the account is not
	// provisioned yet — cache only real entries so a later turn refetches rather
	// than spending the TTL on suffix-guessed uids.
	if len(entries) > 0 {
		devinCatalogCache.Lock()
		if len(devinCatalogCache.entries) >= devinCatalogCacheMax {
			devinCatalogCache.entries = map[string]devinCatalogCached{}
		}
		devinCatalogCache.entries[key] = devinCatalogCached{expires: time.Now().Add(devinCatalogTTL), entries: entries}
		devinCatalogCache.Unlock()
	}
	return entries, nil
}

// listDevinModels returns the wire uids the account can chat with. An empty
// baseURL uses DevinDefaultBaseURL.
func listDevinModels(ctx context.Context, client HTTPDoer, baseURL string, tok OAuthToken) ([]Model, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = DevinDefaultBaseURL
	}
	entries, err := devinFetchCatalog(ctx, client, base, tok.AccessToken)
	if err != nil {
		return nil, err
	}
	models := make([]Model, 0, len(entries))
	for _, entry := range entries {
		if entry.disabled {
			continue
		}
		window := int(entry.contextMax)
		if window <= 0 {
			window = 262144
		}
		models = append(models, Model{ID: entry.uid, API: VendorDevin, Provider: VendorDevin,
			ContextWindow: window, Input: devinModelInput(entry.images)})
	}
	return models, nil
}

func devinModelInput(images bool) []string {
	if images {
		return []string{"text", "image"}
	}
	return []string{"text"}
}

// devinResolveModelUID maps a configured model name (a logical family id or a
// raw wire uid) onto the wire uid for the requested effort. When the catalog
// cannot be reached the configured name is passed through unchanged.
func devinResolveModelUID(ctx context.Context, client HTTPDoer, base, session, modelID, effort string) string {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" || modelID == devinModelRouterID {
		return modelID
	}
	entries, err := devinFetchCatalog(ctx, client, base, session)
	if err != nil {
		return devinSuffixModelUID(modelID, effort)
	}
	for _, entry := range entries {
		if entry.uid == modelID {
			return modelID
		}
	}
	normalized := devinNormalizeLabel(modelID)
	var lane []devinCatalogEntry
	var defaultUID string
	for _, entry := range entries {
		if entry.disabled || entry.family == nil || devinNormalizeLabel(entry.family.label) != normalized {
			continue
		}
		lane = append(lane, entry)
		if defaultUID == "" && (entry.isDefault || entry.family.isDefaultModelInFamily) {
			defaultUID = entry.uid
		}
	}
	if len(lane) == 0 {
		return devinSuffixModelUID(modelID, effort)
	}
	if uid := devinEffortMember(lane, effort); uid != "" {
		return uid
	}
	if defaultUID != "" {
		return defaultUID
	}
	if uid := devinEffortMember(lane, "high"); uid != "" {
		return uid
	}
	return lane[0].uid
}

// devinEffortMember picks the family member whose declared effort matches.
func devinEffortMember(lane []devinCatalogEntry, effort string) string {
	effort = strings.ToLower(strings.TrimSpace(effort))
	if effort == "" {
		return ""
	}
	for _, entry := range lane {
		if entry.family == nil {
			continue
		}
		for _, meta := range entry.family.entries {
			if meta.value == nil {
				continue
			}
			if !devinIsEffortKey(meta.key) {
				continue
			}
			if devinEffortName(meta.value.name) == effort {
				return entry.uid
			}
		}
	}
	return ""
}

func devinIsEffortKey(key string) bool {
	switch devinNormalizeLabel(key) {
	case "effort", "reasoning effort", "thinking":
		return true
	}
	return false
}

// devinEffortName normalizes an effort display name ("X High", "No Thinking").
func devinEffortName(name string) string {
	normalized := devinNormalizeLabel(name)
	switch normalized {
	case "none", "no thinking", "nothinking":
		return "off"
	}
	return normalized
}

// devinNormalizeLabel lowercases and collapses punctuation to single spaces.
func devinNormalizeLabel(value string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(strings.TrimSpace(value)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			space = false
		default:
			if !space && b.Len() > 0 {
				b.WriteByte(' ')
				space = true
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// devinSuffixModelUID is the offline fallback: Devin names most effort tiers
// `<base>-<effort>`.
func devinSuffixModelUID(modelID, effort string) string {
	effort = strings.ToLower(strings.TrimSpace(effort))
	if effort == "" || effort == "off" || effort == "none" {
		return modelID
	}
	if strings.HasSuffix(modelID, "-"+effort) {
		return modelID
	}
	return modelID + "-" + effort
}
