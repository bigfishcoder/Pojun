package agent

import "testing"

// 维度推断的口径钉死：payment 只认「动钱」的词。
//
// 背景（任务 3 实测）：旧规则把「回调」当 payment 关键词，webhook 探针、OAuth
// 回调、异步通知全部被归成 payment，覆盖矩阵据此认为资金面「已测」，于是引擎
// 不再提示缺口——全程只做只读 GET，钱的面一次没碰。
func TestInferDimensionPaymentTooBroad(t *testing.T) {
	cases := []struct {
		name string
		text string
		want string
	}{
		{"webhook 回调不再算资金面", "tg_bot_callback webhook 回调入口探测", ""},
		{"OAuth 回调归它真正的手法（SSRF），不是资金面", "登录回调 callback 参数 SSRF 探测", dimSSRF},
		{"充值算资金面", "充值下单接口金额篡改与负数验证", dimPayment},
		{"提现算资金面", "提现地址越权改绑", dimPayment},
		{"红包领取算资金面", "红包 claim 并发重复领取", dimPayment},
		{"订单越权算资金面", "订单归属 IDOR 横向越权", dimPayment},
	}
	for _, c := range cases {
		if got := inferDimension(c.text); got != c.want {
			t.Errorf("%s: inferDimension(%q)=%q want %q", c.name, c.text, got, c.want)
		}
	}
}

// 显式 dimension 优先于文本推断，保持既有契约。
func TestIntentDimensionExplicitWins(t *testing.T) {
	if got := intentDimension("payment", "只读枚举资产"); got != dimPayment {
		t.Fatalf("explicit dimension should win, got %q", got)
	}
	if got := intentDimension("", "提现接口金额篡改"); got != dimPayment {
		t.Fatalf("inferred dimension should be payment, got %q", got)
	}
}
