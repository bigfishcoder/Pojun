package agent

import (
	"encoding/json"
	"testing"

	"github.com/chu0119/pojun/db"
)

func mustPayload(v map[string]any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func TestBuildCoverageMatrix(t *testing.T) {
	assets := []db.CoverageAsset{
		{ID: 1, Type: "service", Label: "https://a.example.com"},
		{ID: 2, Type: "endpoint", Label: "https://a.example.com/api/user?id=1"},
		{ID: 3, Type: "subdomain", Label: "api.example.com"},
		{ID: 4, Type: "ip", Label: "10.0.0.1"},
	}
	intents := []db.CoverageIntentRecord{
		{ID: 11, State: "done", Payload: mustPayload(map[string]any{"summary": "authz test", "dimension": "authz"}), AssetIDs: []int64{1}, Yields: 2},
		{ID: 12, State: "exhausted", Payload: mustPayload(map[string]any{"summary": "sqli test"}), AssetIDs: []int64{2}, Yields: 0},
		{ID: 13, State: "running", Payload: mustPayload(map[string]any{"summary": "sql injection again"}), AssetIDs: []int64{2}, Yields: 0},
		{ID: 14, State: "open", Payload: mustPayload(map[string]any{"summary": "upload probe", "dimension": "upload"}), AssetIDs: []int64{3}, Yields: 0},
	}
	findings := []db.CoverageFindingRecord{
		{ID: 21, Severity: "high", Vulnclass: "IDOR", Summary: "horizontal idor", AssetIDs: []int64{2}},
	}
	m := BuildCoverageMatrix(assets, intents, findings)
	if m.Assets != 4 || m.Tested != 2 || m.InProgress != 1 || m.UntestedAssets != 1 || m.Findings != 1 {
		t.Fatalf("summary = assets=%d tested=%d in_progress=%d untested=%d findings=%d",
			m.Assets, m.Tested, m.InProgress, m.UntestedAssets, m.Findings)
	}
	cell := func(typ, dim string) CoverageCell {
		for _, c := range m.Cells {
			if c.AssetType == typ && c.Dimension == dim {
				return c
			}
		}
		return CoverageCell{}
	}
	if c := cell("service", "authz"); c.Done != 1 || c.Total != 1 {
		t.Fatalf("service/authz = %+v", c)
	}
	// endpoint/injection: running wins over exhausted zero-yield
	if c := cell("endpoint", "injection"); c.Running != 1 || c.ZeroYield != 0 {
		t.Fatalf("endpoint/injection = %+v", c)
	}
	// finding inferred as authz and takes priority
	if c := cell("endpoint", "authz"); c.Finding != 1 {
		t.Fatalf("endpoint/authz = %+v", c)
	}
	if c := cell("subdomain", "upload"); c.Open != 1 {
		t.Fatalf("subdomain/upload = %+v", c)
	}
	// ip has no intent/finding → untested in every dimension (it may fall outside
	// the top-8 gap window because its asset-type weight is low).
	if c := cell("ip", "authz"); c.Untested != 1 {
		t.Fatalf("ip/authz = %+v", c)
	}
	if len(m.TopGaps) == 0 {
		t.Fatal("top gaps empty")
	}
}

func TestBuildCoverageMatrixEmpty(t *testing.T) {
	m := BuildCoverageMatrix(nil, nil, nil)
	if m == nil || m.Assets != 0 || len(m.Cells) != 0 {
		t.Fatalf("empty matrix = %+v", m)
	}
}

func TestIntentDimensionExport(t *testing.T) {
	if got := IntentDimension("", "sql injection on /api"); got != dimInjection {
		t.Fatalf("infer = %q", got)
	}
	if got := IntentDimension("idor", "whatever"); got != dimAuthz {
		t.Fatalf("explicit = %q", got)
	}
	if DimensionLabel(dimAuthz) == "" || DimensionTip(dimAuthz) == "" {
		t.Fatal("label/tip empty")
	}
}

// 资金面「跑完 + 有产出」不等于「验证过钱」。
//
// 实测遮蔽链：一条意图做了订单接口的只读枚举，summary 含「订单」被判成
// payment，state=done 且 yields>0 → 覆盖矩阵记 done → 引擎不再提示资金缺口，
// 而全程没有一条写请求。这里钉死：payment 维度 done 仍算未测，只有 finding
// 才算覆盖。
func TestCoveragePaymentRequiresFinding(t *testing.T) {
	assets := []db.CoverageAsset{
		{ID: 1, Type: "endpoint", Label: "https://t/api/order"},
		{ID: 2, Type: "endpoint", Label: "https://t/api/withdraw"},
	}
	intents := []db.CoverageIntentRecord{
		// 只读枚举，跑完且有产出，显式标 payment
		{ID: 11, State: "done", Payload: mustPayload(map[string]any{"summary": "订单列表枚举", "dimension": "payment"}), AssetIDs: []int64{1}, Yields: 3},
		// 另有一条非 payment 维度的只读意图，证明其他维度不受影响
		{ID: 12, State: "done", Payload: mustPayload(map[string]any{"summary": "tls 指纹", "dimension": "recon"}), AssetIDs: []int64{2}, Yields: 1},
	}
	m := BuildCoverageMatrix(assets, intents, nil)
	cell := func(typ, dim string) CoverageCell {
		for _, c := range m.Cells {
			if c.AssetType == typ && c.Dimension == dim {
				return c
			}
		}
		return CoverageCell{}
	}
	if c := cell("endpoint", dimPayment); c.Untested != 2 || c.Done != 0 {
		t.Fatalf("payment 维度应为未测（只读意图不算覆盖），实际 %+v", c)
	}
	if c := cell("endpoint", dimRecon); c.Done != 1 {
		t.Fatalf("recon 维度不受 payment 特判影响，实际 %+v", c)
	}

	// 一旦出现资金类 finding，该资产×payment 才算覆盖。
	findings := []db.CoverageFindingRecord{
		{ID: 21, Severity: "high", Vulnclass: "PaymentTampering", Summary: "订单金额篡改", AssetIDs: []int64{1}},
	}
	m2 := BuildCoverageMatrix(assets, intents, findings)
	for _, c := range m2.Cells {
		if c.AssetType == "endpoint" && c.Dimension == dimPayment {
			if c.Finding != 1 || c.Total != 2 {
				t.Fatalf("有 finding 的 payment 单元 = %+v", c)
			}
			return
		}
	}
	t.Fatal("未找到 endpoint/payment 单元")
}

// add_intent 的 dimension 必须落库：coverage 与去重都按 payload.dimension
// 优先、summary 推断兜底。不落库时显式维度对矩阵没有任何作用。
func TestIntentDimensionPersistedInPayload(t *testing.T) {
	var it intentItem
	if err := json.Unmarshal([]byte(`{"summary":"订单改价验证","dimension":"支付","asset_ids":[1]}`), &it); err != nil {
		t.Fatal(err)
	}
	if it.Dimension != "支付" {
		t.Fatalf("反序列化 dimension = %q", it.Dimension)
	}
	if d := normalizeDimension(it.Dimension); d != dimPayment {
		t.Fatalf("normalizeDimension(支付) = %q, 期望 %q", d, dimPayment)
	}
	// 显式维度必须压过 summary 关键词推断：summary 里没有资金词也应归 payment。
	if d := intentDimension(it.Dimension, "验证一个业务逻辑缺陷"); d != dimPayment {
		t.Fatalf("显式维度未生效：%q", d)
	}
}
