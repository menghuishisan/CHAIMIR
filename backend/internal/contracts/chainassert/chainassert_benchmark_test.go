// chainassert_benchmark_test 测量链上断言判定与结果摘要的热点路径。
package chainassert

import (
	"encoding/json"
	"strings"
	"testing"

	"chaimir/pkg/jsonvalue"
)

func TestChainJSONPrecisionAndRedaction(t *testing.T) {
	raw := json.RawMessage(`{"value":9007199254740993,"nested":[{"api_key":"private","limit":1e1000000000}]}`)
	summary, err := ShortJSON(raw)
	if err != nil || !strings.Contains(summary, "9007199254740993") || !strings.Contains(summary, "1e1000000000") || strings.Contains(summary, "private") {
		t.Fatalf("unexpected summary %s (%v)", summary, err)
	}
	canonical, err := jsonvalue.Canonical(raw)
	if err != nil || string(canonical) != `{"nested":[{"api_key":"private","limit":1e+1000000000}],"value":9007199254740993}` {
		t.Fatalf("canonical=%s err=%v", canonical, err)
	}
	if !jsonvalue.Equal(json.Number("9007199254740993.00"), json.Number("90071992547409930e-1")) || jsonvalue.Equal(json.Number("9007199254740993"), json.Number("9007199254740992")) {
		t.Fatal("inexact numeric comparison")
	}
	for _, invalid := range []json.RawMessage{json.RawMessage(`{"a":1,"\u0061":2}`), json.RawMessage(`{"v":[{"x":1,"x":2}]}`), json.RawMessage{'"', 255, '"'}} {
		if _, err := ShortJSON(invalid); err == nil || jsonvalue.Equal(invalid, invalid) {
			t.Errorf("accepted ambiguous JSON %q", invalid)
		}
	}
}

// BenchmarkCheck 测量单条断言包含脱敏 JSON 摘要时的端到端判定成本。
func BenchmarkCheck(b *testing.B) {
	assertion, err := FromMap(map[string]any{
		"target": "balance",
		"field":  "balance",
		"op":     OperationEq,
		"value":  100,
	})
	if err != nil {
		b.Fatal(err)
	}
	actual := map[string]any{
		"balance": 100,
		"owner":   "0x1234567890abcdef",
		"api_key": "benchmark-secret",
		"nonce":   7,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Check(assertion, actual); err != nil {
			b.Fatal(err)
		}
	}
}
