package services

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"

	"cogitor-iot/internal/db"
	"cogitor-iot/internal/models"
	"cogitor-iot/internal/protocol"
)

// External-plugin discovery contract on the rules bus (see
// docs/en/20-external-plugin-discovery.md). A plugin publishes one JSON
// envelope to {prefix}/commands/{slug}/_platform/{pluginID}/discovery and gets
// exactly one reply on {prefix}/events/{slug}/_platform/{pluginID}/discovery/reply.
const (
	DiscoveryPageDefault      = 50
	DiscoveryPageMax          = 200
	DiscoveryPayloadBudget    = 64 * 1024 // list frames are trimmed to fit; single-device replies are not
	DiscoveryCatalogTTL       = 30 * time.Second
	DiscoveryCatalogMax       = 512
)

// Discovery error codes.
const (
	DiscErrBadRequest     = "bad_request"
	DiscErrUnknownMethod  = "unknown_method"
	DiscErrUnknownProduct = "unknown_product"
	DiscErrUnknownDevice  = "unknown_device"
	DiscErrOffline        = "offline"
	DiscErrTimeout        = "timeout"
	DiscErrFailed         = "failed"
	DiscErrOverloaded     = "overloaded"
	DiscErrRateLimited    = "rate_limited"
)

var discoveryMethods = []string{
	"platform.hello",
	"platform.list_devices",
	"platform.get_device",
	"platform.list_products",
	"platform.list_methods",
	"platform.invoke_rpc",
}

// DiscoveryMethods returns the canonical method names understood by HandleDiscovery.
func DiscoveryMethods() []string {
	return append([]string(nil), discoveryMethods...)
}

var discoveryIDRe = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

// DiscoveryRequest is the plugin → platform envelope.
type DiscoveryRequest struct {
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
	TS     int64           `json:"ts,omitempty"`
}

// DiscoveryError is the machine-readable failure carried by an error reply.
type DiscoveryError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// DiscoveryReply is the platform → plugin envelope: exactly one per request.
type DiscoveryReply struct {
	ID     string          `json:"id"`
	OK     bool            `json:"ok"`
	Method string          `json:"method,omitempty"`
	TS     int64           `json:"ts"`
	Result any             `json:"result,omitempty"`
	Error  *DiscoveryError `json:"error,omitempty"`
}

// NewDiscoveryError builds an error reply for failures detected before or
// outside HandleDiscovery (rate limit, queue overflow).
func NewDiscoveryError(id, method, code, message string) *DiscoveryReply {
	canon, _ := normalizeDiscoveryMethod(method)
	if canon == "" {
		canon = strings.TrimSpace(method)
	}
	return &DiscoveryReply{ID: id, OK: false, Method: canon, TS: db.NowMS(), Error: &DiscoveryError{Code: code, Message: message}}
}

// ParseDiscoveryRequest validates the envelope. It returns a non-nil reply only
// when the request has a usable id and fails envelope validation; an unusable
// envelope comes back as (nil, nil) and is dropped by the caller.
func ParseDiscoveryRequest(payload []byte) (*DiscoveryRequest, *DiscoveryReply) {
	var req DiscoveryRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, nil
	}
	if !discoveryIDRe.MatchString(req.ID) {
		return nil, nil
	}
	if strings.TrimSpace(req.Method) == "" {
		return &req, NewDiscoveryError(req.ID, "", DiscErrBadRequest, "method required")
	}
	return &req, nil
}

func normalizeDiscoveryMethod(name string) (string, bool) {
	n := strings.TrimSpace(name)
	if n == "" {
		return "", false
	}
	if !strings.HasPrefix(n, "platform.") {
		n = "platform." + n
	}
	for _, m := range discoveryMethods {
		if m == n {
			return m, true
		}
	}
	return "", false
}

// HandleDiscovery executes one discovery request scoped to the plugin's
// account. The caller is responsible for accountID coming from the plugin's
// MQTT username, not from the request body.
func (p *Platform) HandleDiscovery(ctx context.Context, accountID int64, accountSlug, pluginID string, req DiscoveryRequest) *DiscoveryReply {
	method, ok := normalizeDiscoveryMethod(req.Method)
	if !ok {
		return NewDiscoveryError(req.ID, req.Method, DiscErrUnknownMethod, "unknown method; ask platform.hello for the list")
	}
	if accountID <= 0 {
		return NewDiscoveryError(req.ID, method, DiscErrFailed, "plugin account not found")
	}
	var (
		result any
		derr   *DiscoveryError
	)
	switch method {
	case "platform.hello":
		result = p.discoveryHello(accountSlug, pluginID)
	case "platform.list_devices":
		result, derr = p.discoveryListDevices(req.ID, method, accountID, req.Params)
	case "platform.get_device":
		result, derr = p.discoveryGetDevice(accountSlug, req.Params)
	case "platform.list_products":
		result, derr = p.discoveryListProducts(req.ID, method, accountID, req.Params)
	case "platform.list_methods":
		result, derr = p.discoveryListMethods(ctx, accountID, accountSlug, pluginID, req.Params)
	case "platform.invoke_rpc":
		result, derr = p.discoveryInvokeRPC(ctx, accountSlug, pluginID, req.Params)
	}
	if derr != nil {
		return &DiscoveryReply{ID: req.ID, OK: false, Method: method, TS: db.NowMS(), Error: derr}
	}
	return &DiscoveryReply{ID: req.ID, OK: true, Method: method, TS: db.NowMS(), Result: result}
}

func decodeDiscoveryParams(raw json.RawMessage, dst any) *DiscoveryError {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	if err := json.Unmarshal(trimmed, dst); err != nil {
		return &DiscoveryError{Code: DiscErrBadRequest, Message: "invalid params: " + err.Error()}
	}
	return nil
}

func discoveryErr(code, message string) *DiscoveryError {
	return &DiscoveryError{Code: code, Message: message}
}

// ─── platform.hello ──────────────────────────────────────────────────────────

func (p *Platform) discoveryHello(accountSlug, pluginID string) map[string]any {
	prefix := strings.TrimRight(p.Cfg.Rules.Prefix, "/")
	defMS := int(defaultRPCWaitTimeout / time.Millisecond)
	if d := p.Cfg.Platform.RPCDefaultTimeout; d > 0 {
		defMS = int(d / time.Millisecond)
	}
	maxMS := 0
	if m := p.Cfg.Platform.RPCMaxTimeout; m > 0 {
		maxMS = int(m / time.Millisecond)
	}
	return map[string]any{
		"contract": protocol.DiscoveryContract,
		"methods":  DiscoveryMethods(),
		"limits": map[string]any{
			"page_default":         DiscoveryPageDefault,
			"page_max":             DiscoveryPageMax,
			"payload_budget_bytes": DiscoveryPayloadBudget,
			"catalog_ttl_sec":      int(DiscoveryCatalogTTL / time.Second),
			"rpc_timeout_default_ms": defMS,
			"rpc_timeout_max_ms":     maxMS,
		},
		"bus": map[string]any{
			"prefix":        prefix,
			"events":        protocol.RulesEventsRootForAccount(prefix, accountSlug),
			"commands":      protocol.RulesCommandsRootForAccount(prefix, accountSlug),
			"command_topic": protocol.RulesDiscoveryCommandFor(prefix, accountSlug, pluginID),
			"reply_topic":   protocol.RulesDiscoveryReplyFor(prefix, accountSlug, pluginID),
			"reply_qos":     1,
		},
	}
}

// ─── cursors and byte-budget trimming ────────────────────────────────────────

type discoveryCursor struct {
	Offset int    `json:"o"`
	Sort   string `json:"s,omitempty"`
	Desc   bool   `json:"d,omitempty"`
	Filter string `json:"f"`
}

func encodeDiscoveryCursor(c discoveryCursor) string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeDiscoveryCursor(s string) (discoveryCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return discoveryCursor{}, errors.New("malformed cursor")
	}
	var c discoveryCursor
	if err := json.Unmarshal(raw, &c); err != nil || c.Offset < 0 || len(raw) > 512 {
		return discoveryCursor{}, errors.New("malformed cursor")
	}
	return c, nil
}

// discoveryFilterKey fingerprints the query a cursor belongs to, so paging a
// different filter set with a stale cursor is rejected instead of silently
// returning rows from another ordering.
func discoveryFilterKey(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:6])
}

func discoveryReplySize(id, method string, result any) int {
	raw, err := json.Marshal(&DiscoveryReply{ID: id, OK: true, Method: method, TS: db.NowMS(), Result: result})
	if err != nil {
		return 0
	}
	return len(raw)
}

// ─── platform.list_devices ───────────────────────────────────────────────────

// DiscoveryDeviceSummary is the per-device projection returned by list_devices.
type DiscoveryDeviceSummary struct {
	ProductID  string   `json:"product_id"`
	DeviceID   string   `json:"device_id"`
	Name       string   `json:"name,omitempty"`
	Status     string   `json:"status"`
	Enabled    bool     `json:"enabled"`
	Transports []string `json:"transports,omitempty"`
	FWVersion  string   `json:"fw_version,omitempty"`
	LastSeenAt *int64   `json:"last_seen_at,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Features   []string `json:"features,omitempty"`
}

// DiscoveryDeviceDetail is what get_device returns: the summary plus the full
// attribute state, the declared product schema and live connection info.
type DiscoveryDeviceDetail struct {
	DiscoveryDeviceSummary
	Description string                 `json:"description,omitempty"`
	Reported    map[string]any         `json:"reported"`
	Desired     map[string]any         `json:"desired"`
	Methods     []models.ProductMethod `json:"methods"`
	Connection  map[string]any         `json:"connection,omitempty"`
}

// DiscoveryDevicePage is one list_devices reply.
type DiscoveryDevicePage struct {
	Items      []DiscoveryDeviceSummary `json:"items"`
	Total      int                      `json:"total"`
	Limit      int                      `json:"limit"`
	HasMore    bool                     `json:"has_more"`
	NextCursor string                   `json:"next_cursor,omitempty"`
}

func discoverySummary(d *models.Device, features []string) DiscoveryDeviceSummary {
	return DiscoveryDeviceSummary{
		ProductID:  d.ProductID,
		DeviceID:   d.DeviceID,
		Name:       d.Name,
		Status:     d.Status,
		Enabled:    d.Enabled,
		Transports: d.Transports,
		FWVersion:  d.FwVersion,
		LastSeenAt: d.LastSeenAt,
		Tags:       d.Tags,
		Features:   features,
	}
}

// reportedFeatures fetches the reported `features` token list for a set of
// devices in one query (the per-device GetAttributes would be N+1 here).
func (p *Platform) reportedFeatures(pks []int64) map[int64][]string {
	out := map[int64][]string{}
	if len(pks) == 0 {
		return out
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(pks)), ",")
	args := make([]any, len(pks))
	for i, pk := range pks {
		args[i] = pk
	}
	rows, err := p.DB.Query(`SELECT device_pk, value_json FROM device_attributes_reported WHERE key='features' AND device_pk IN (`+ph+`)`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var pk int64
		var raw string
		if err := rows.Scan(&pk, &raw); err != nil {
			continue
		}
		var toks []string
		if err := json.Unmarshal([]byte(raw), &toks); err != nil {
			continue
		}
		for i := range toks {
			toks[i] = strings.ToLower(strings.TrimSpace(toks[i]))
		}
		out[pk] = toks
	}
	return out
}

func (p *Platform) discoveryListDevices(reqID, method string, accountID int64, params json.RawMessage) (any, *DiscoveryError) {
	var in struct {
		ProductID string `json:"product_id"`
		Status    string `json:"status"`
		Tag       string `json:"tag"`
		Q         string `json:"q"`
		Transport string `json:"transport"`
		Sort      string `json:"sort"`
		Dir       string `json:"dir"`
		Limit     int    `json:"limit"`
		Cursor    string `json:"cursor"`
	}
	if derr := decodeDiscoveryParams(params, &in); derr != nil {
		return nil, derr
	}
	switch in.Transport {
	case "", "mqtt", "coap", "none":
	default:
		return nil, discoveryErr(DiscErrBadRequest, "transport must be mqtt, coap or none")
	}
	if !ValidDeviceSort(in.Sort) {
		return nil, discoveryErr(DiscErrBadRequest, "unsupported sort")
	}
	desc := strings.EqualFold(in.Dir, "desc")
	limit := in.Limit
	if limit <= 0 {
		limit = DiscoveryPageDefault
	}
	if limit > DiscoveryPageMax {
		limit = DiscoveryPageMax
	}
	fkey := discoveryFilterKey(in.ProductID, in.Status, in.Tag, in.Q, in.Transport, in.Sort, in.Dir)
	offset := 0
	if in.Cursor != "" {
		c, err := decodeDiscoveryCursor(in.Cursor)
		if err != nil {
			return nil, discoveryErr(DiscErrBadRequest, err.Error())
		}
		if c.Filter != fkey || c.Sort != in.Sort || c.Desc != desc {
			return nil, discoveryErr(DiscErrBadRequest, "cursor does not match this query; restart paging without a cursor")
		}
		offset = c.Offset
	}
	devs, total, err := p.QueryDevices(DeviceQuery{
		AccountID: accountID,
		ProductID: in.ProductID,
		Status:    in.Status,
		Search:    in.Q,
		Tag:       in.Tag,
		Transport: in.Transport,
		Sort:      in.Sort,
		Desc:      desc,
		Limit:     limit,
		Offset:    offset,
	})
	if err != nil {
		return nil, discoveryErr(DiscErrFailed, "device query failed")
	}
	pks := make([]int64, len(devs))
	for i := range devs {
		pks[i] = devs[i].ID
	}
	feats := p.reportedFeatures(pks)
	items := make([]DiscoveryDeviceSummary, 0, len(devs))
	for i := range devs {
		items = append(items, discoverySummary(&devs[i], feats[devs[i].ID]))
	}
	page := DiscoveryDevicePage{Items: items, Total: total, Limit: limit}
	for {
		next := offset + len(page.Items)
		page.HasMore = next < total
		page.NextCursor = ""
		if page.HasMore {
			page.NextCursor = encodeDiscoveryCursor(discoveryCursor{Offset: next, Sort: in.Sort, Desc: desc, Filter: fkey})
		}
		if len(page.Items) <= 1 || discoveryReplySize(reqID, method, &page) <= DiscoveryPayloadBudget {
			return &page, nil
		}
		// Trim trailing devices until the frame fits; the cursor points at the
		// first device left out so the client resumes without a gap.
		page.Items = page.Items[:len(page.Items)-1]
	}
}

// ─── platform.get_device ─────────────────────────────────────────────────────

func (p *Platform) discoveryGetDevice(accountSlug string, params json.RawMessage) (any, *DiscoveryError) {
	var in struct {
		ProductID string `json:"product_id"`
		DeviceID  string `json:"device_id"`
	}
	if derr := decodeDiscoveryParams(params, &in); derr != nil {
		return nil, derr
	}
	in.ProductID, in.DeviceID = strings.TrimSpace(in.ProductID), strings.TrimSpace(in.DeviceID)
	if in.ProductID == "" || in.DeviceID == "" {
		return nil, discoveryErr(DiscErrBadRequest, "product_id and device_id required")
	}
	d, err := p.GetDeviceByAccountIdentity(accountSlug, in.ProductID, in.DeviceID)
	if err != nil {
		return nil, discoveryErr(DiscErrUnknownDevice, in.ProductID+"."+in.DeviceID+" not found in this account")
	}
	reported, desired, _ := p.GetAttributes(d.ID)
	methods := []models.ProductMethod{}
	if pr, err := p.GetProduct(d.ProductPK); err == nil && pr != nil && pr.Methods != nil {
		methods = pr.Methods
	}
	feats := p.reportedFeatures([]int64{d.ID})
	detail := DiscoveryDeviceDetail{
		DiscoveryDeviceSummary: discoverySummary(d, feats[d.ID]),
		Description:            d.Description,
		Reported:               reported,
		Desired:                desired,
		Methods:                methods,
		Connection:             p.DeviceConnectionInfo(d),
	}
	return &detail, nil
}

// ─── platform.list_products ──────────────────────────────────────────────────

// DiscoveryProduct is one product with its declared method schema.
type DiscoveryProduct struct {
	ProductID   string                 `json:"product_id"`
	Name        string                 `json:"name"`
	Description string                 `json:"description,omitempty"`
	Methods     []models.ProductMethod `json:"methods"`
}

// DiscoveryProductPage is one list_products reply.
type DiscoveryProductPage struct {
	Items      []DiscoveryProduct `json:"items"`
	Total      int                `json:"total"`
	Limit      int                `json:"limit"`
	HasMore    bool               `json:"has_more"`
	NextCursor string             `json:"next_cursor,omitempty"`
}

func (p *Platform) discoveryListProducts(reqID, method string, accountID int64, params json.RawMessage) (any, *DiscoveryError) {
	var in struct {
		Limit  int    `json:"limit"`
		Cursor string `json:"cursor"`
	}
	if derr := decodeDiscoveryParams(params, &in); derr != nil {
		return nil, derr
	}
	limit := in.Limit
	if limit <= 0 {
		limit = DiscoveryPageDefault
	}
	if limit > DiscoveryPageMax {
		limit = DiscoveryPageMax
	}
	fkey := discoveryFilterKey("products")
	offset := 0
	if in.Cursor != "" {
		c, err := decodeDiscoveryCursor(in.Cursor)
		if err != nil {
			return nil, discoveryErr(DiscErrBadRequest, err.Error())
		}
		if c.Filter != fkey {
			return nil, discoveryErr(DiscErrBadRequest, "cursor does not match this query")
		}
		offset = c.Offset
	}
	all, err := p.ListProducts(accountID)
	if err != nil {
		return nil, discoveryErr(DiscErrFailed, "product query failed")
	}
	total := len(all)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	items := make([]DiscoveryProduct, 0, end-offset)
	for _, pr := range all[offset:end] {
		ms := pr.Methods
		if ms == nil {
			ms = []models.ProductMethod{}
		}
		items = append(items, DiscoveryProduct{ProductID: pr.ProductID, Name: pr.Name, Description: pr.Description, Methods: ms})
	}
	page := DiscoveryProductPage{Items: items, Total: total, Limit: limit}
	for {
		next := offset + len(page.Items)
		page.HasMore = next < total
		page.NextCursor = ""
		if page.HasMore {
			page.NextCursor = encodeDiscoveryCursor(discoveryCursor{Offset: next, Filter: fkey})
		}
		if len(page.Items) <= 1 || discoveryReplySize(reqID, method, &page) <= DiscoveryPayloadBudget {
			return &page, nil
		}
		page.Items = page.Items[:len(page.Items)-1]
	}
}

// ─── platform.list_methods ───────────────────────────────────────────────────

// DiscoveryMethodsResult is one list_methods reply. Source is "schema" (product
// definition) or "live" (firmware catalog from rpc-list). Degraded is set when
// source="auto" fell back to the schema, with the reason it did.
type DiscoveryMethodsResult struct {
	ProductID string          `json:"product_id"`
	DeviceID  string          `json:"device_id,omitempty"`
	Source    string          `json:"source"`
	Methods   json.RawMessage `json:"methods"`
	Cached    bool            `json:"cached,omitempty"`
	CachedAt  int64           `json:"cached_at,omitempty"`
	Degraded  string          `json:"degraded,omitempty"`
}

type discoveryCatalogEntry struct {
	data json.RawMessage
	at   time.Time
}

type discoveryCatalogCache struct {
	mu      sync.Mutex
	entries map[int64]discoveryCatalogEntry
}

func (c *discoveryCatalogCache) get(devicePK int64, now time.Time) (discoveryCatalogEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[devicePK]
	if !ok || now.Sub(e.at) > DiscoveryCatalogTTL {
		return discoveryCatalogEntry{}, false
	}
	return e, true
}

func (c *discoveryCatalogCache) put(devicePK int64, data json.RawMessage, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.entries[devicePK]; !exists && len(c.entries) >= DiscoveryCatalogMax {
		for k, e := range c.entries {
			if now.Sub(e.at) > DiscoveryCatalogTTL {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= DiscoveryCatalogMax {
			var oldestK int64
			var oldest time.Time
			first := true
			for k, e := range c.entries {
				if first || e.at.Before(oldest) {
					oldestK, oldest, first = k, e.at, false
				}
			}
			delete(c.entries, oldestK)
		}
	}
	c.entries[devicePK] = discoveryCatalogEntry{data: append(json.RawMessage(nil), data...), at: now}
}

func isJSONArray(raw string) bool {
	t := bytes.TrimSpace([]byte(raw))
	return len(t) > 0 && t[0] == '['
}

func (p *Platform) discoveryListMethods(ctx context.Context, accountID int64, accountSlug, pluginID string, params json.RawMessage) (any, *DiscoveryError) {
	var in struct {
		ProductID string `json:"product_id"`
		DeviceID  string `json:"device_id"`
		Source    string `json:"source"`
		TimeoutMS int    `json:"timeout_ms"`
		Fresh     bool   `json:"fresh"`
	}
	if derr := decodeDiscoveryParams(params, &in); derr != nil {
		return nil, derr
	}
	in.ProductID, in.DeviceID = strings.TrimSpace(in.ProductID), strings.TrimSpace(in.DeviceID)
	if in.ProductID == "" {
		return nil, discoveryErr(DiscErrBadRequest, "product_id required")
	}
	pr, err := p.GetProductBySlugInAccount(accountID, in.ProductID)
	if err != nil {
		return nil, discoveryErr(DiscErrUnknownProduct, "product "+in.ProductID+" not found in this account")
	}
	source := strings.ToLower(strings.TrimSpace(in.Source))
	if source == "" {
		source = "auto"
	}
	switch source {
	case "schema", "live", "auto":
	default:
		return nil, discoveryErr(DiscErrBadRequest, "source must be schema, live or auto")
	}
	schema := func(degraded string) *DiscoveryMethodsResult {
		ms := pr.Methods
		if ms == nil {
			ms = []models.ProductMethod{}
		}
		raw, _ := json.Marshal(ms)
		return &DiscoveryMethodsResult{ProductID: in.ProductID, DeviceID: in.DeviceID, Source: "schema", Methods: raw, Degraded: degraded}
	}
	if source == "schema" {
		return schema(""), nil
	}
	if in.DeviceID == "" {
		if source == "auto" {
			return schema("no device_id"), nil
		}
		return nil, discoveryErr(DiscErrBadRequest, "device_id required for source=live")
	}
	d, err := p.GetDeviceByAccountIdentity(accountSlug, in.ProductID, in.DeviceID)
	if err != nil {
		return nil, discoveryErr(DiscErrUnknownDevice, in.ProductID+"."+in.DeviceID+" not found in this account")
	}
	if d.Status != "online" {
		if source == "auto" {
			return schema("offline"), nil
		}
		return nil, discoveryErr(DiscErrOffline, "device is offline")
	}
	if !in.Fresh {
		if e, ok := p.discCatalogs.get(d.ID, time.Now()); ok {
			return &DiscoveryMethodsResult{
				ProductID: in.ProductID, DeviceID: in.DeviceID, Source: "live",
				Methods: e.data, Cached: true, CachedAt: e.at.UnixMilli(),
			}, nil
		}
	}
	call, err := p.InvokeRPC(ctx, d, RPCRequest{
		Method:        "rpc-list",
		Params:        map[string]any{},
		TimeoutMS:     in.TimeoutMS,
		CorrelationID: "extplg:" + pluginID,
	}, true)
	if err != nil {
		reason := "rpc_failed"
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			reason = "timeout"
		}
		if source == "auto" {
			return schema(reason), nil
		}
		if reason == "timeout" {
			return nil, discoveryErr(DiscErrTimeout, "no reply to rpc-list in time")
		}
		return nil, discoveryErr(DiscErrFailed, "rpc-list failed: "+err.Error())
	}
	if call.Status != "ok" {
		reason := "rpc_failed"
		if call.Status == "timeout" {
			reason = "timeout"
		}
		if source == "auto" {
			return schema(reason), nil
		}
		if reason == "timeout" {
			return nil, discoveryErr(DiscErrTimeout, "device did not answer rpc-list in time")
		}
		return nil, discoveryErr(DiscErrFailed, "device answered rpc-list with status "+call.Status)
	}
	if call.DataJSON == nil || !isJSONArray(*call.DataJSON) {
		if source == "auto" {
			return schema("rpc_failed"), nil
		}
		return nil, discoveryErr(DiscErrFailed, "device returned no method catalog")
	}
	data := json.RawMessage(*call.DataJSON)
	p.discCatalogs.put(d.ID, data, time.Now())
	return &DiscoveryMethodsResult{ProductID: in.ProductID, DeviceID: in.DeviceID, Source: "live", Methods: data}, nil
}

// ─── platform.invoke_rpc ─────────────────────────────────────────────────────

// DiscoveryRPCResult is one invoke_rpc reply. With wait=false (or wait=true on a
// device that answers) Status mirrors the rpc_calls row; Accepted is set when
// the platform queued the call and did not wait for the device.
type DiscoveryRPCResult struct {
	RequestID uint32          `json:"request_id"`
	Status    string          `json:"status"`
	Accepted  bool            `json:"accepted,omitempty"`
	Code      int             `json:"code"`
	Message   string          `json:"message,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
}

func (p *Platform) discoveryInvokeRPC(ctx context.Context, accountSlug, pluginID string, params json.RawMessage) (any, *DiscoveryError) {
	var in struct {
		ProductID string         `json:"product_id"`
		DeviceID  string         `json:"device_id"`
		Method    string         `json:"method"`
		Params    map[string]any `json:"params"`
		TimeoutMS int            `json:"timeout_ms"`
		Wait      *bool          `json:"wait"`
	}
	if derr := decodeDiscoveryParams(params, &in); derr != nil {
		return nil, derr
	}
	in.ProductID, in.DeviceID, in.Method = strings.TrimSpace(in.ProductID), strings.TrimSpace(in.DeviceID), strings.TrimSpace(in.Method)
	if in.ProductID == "" || in.DeviceID == "" || in.Method == "" {
		return nil, discoveryErr(DiscErrBadRequest, "product_id, device_id and method required")
	}
	wait := in.Wait == nil || *in.Wait
	d, err := p.GetDeviceByAccountIdentity(accountSlug, in.ProductID, in.DeviceID)
	if err != nil {
		return nil, discoveryErr(DiscErrUnknownDevice, in.ProductID+"."+in.DeviceID+" not found in this account")
	}
	if wait && d.Status != "online" {
		return nil, discoveryErr(DiscErrOffline, "device is offline")
	}
	call, err := p.InvokeRPC(ctx, d, RPCRequest{
		Method:        in.Method,
		Params:        in.Params,
		TimeoutMS:     in.TimeoutMS,
		CorrelationID: "extplg:" + pluginID,
	}, wait)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return nil, discoveryErr(DiscErrTimeout, "no reply from device in time")
		}
		return nil, discoveryErr(DiscErrFailed, "rpc failed: "+err.Error())
	}
	res := DiscoveryRPCResult{RequestID: call.RequestID, Status: call.Status}
	if !wait {
		res.Accepted = true
		return &res, nil
	}
	if call.Code != nil {
		res.Code = *call.Code
	}
	res.Message = call.Message
	if call.DataJSON != nil {
		res.Data = json.RawMessage(*call.DataJSON)
	}
	return &res, nil
}
