package agent

import (
	"reflect"
	"testing"
)

// TestSensitiveBoundaries 验证各类敏感值的保留范围，避免误遮盖更长的数字串或无效密钥前缀。
func TestSensitiveBoundaries(t *testing.T) {
	cases := map[string]string{
		"请联系13912345678，或者13800001111":        "请联系139****5678，或者138****1111",
		"xak_live_abcd1234ef5678":             "xak_live_abcd1234ef5678",
		"密钥ak_live_abcd1234ef5678":            "密钥ak_live****5678",
		"secret_key=topSecret123":             "secret_key=****",
		"Bearer eyJhbG12345tokenABC":          "Bearer ****",
		"身份证110101199001012345":               "身份证110101********5",
		"银行卡1234567890123456":                 "银行卡1234****3456",
		"邮箱 test@foo.io":                      "邮箱 te***@foo.io",
		"签名 a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6": "签名 a1b2c3d4…(已脱敏)",
		"123456789012345678901":               "123456789012345678901",
	}
	for in, want := range cases {
		if got := Mask(in); got != want {
			t.Errorf("mask %q = %q, want %q", in, got, want)
		}
	}
}

// TestMaskNestedCard 验证多层证据和步骤中的字符串均会脱敏，并检查手机号的检测类型。
func TestMaskNestedCard(t *testing.T) {
	in := map[string]any{"steps": []string{"电话13912345678"}, "evidence": []any{map[string]any{"key": "Bearer aabbccdd"}}}
	want := map[string]any{"steps": []string{"电话139****5678"}, "evidence": []any{map[string]any{"key": "Bearer ****"}}}
	if got := MaskObject(in); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v", got)
	}
	if got := Detect("电话13912345678"); !reflect.DeepEqual(got, []string{"phone"}) {
		t.Fatal(got)
	}
}

// TestUnicodeDigitAndSpaceCompatibility 验证全角数字和特殊空白不会打断号码或凭据的识别。
func TestUnicodeDigitAndSpaceCompatibility(t *testing.T) {
	for src, want := range map[string]string{
		"电话13９１２３４５６７８":                   "电话13９****５６７８",
		"证件１１０１０１１９９００１０１２３４５":            "证件１１０１０１********５",
		"卡号１２３４５６７８９０１２３４５６":              "卡号１２３４****３４５６",
		"Bearer\u3000sampletoken":         "Bearer\u3000****",
		"SecretKey\u00a0=\u00a0samplekey": "SecretKey\u00a0=\u00a0****",
	} {
		if got := Mask(src); got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
}

// TestAPIKeyPrefixes 验证密钥左边界、相邻密钥和多字节分隔符，并检查同类命中只报告一次。
func TestAPIKeyPrefixes(t *testing.T) {
	for _, tc := range []struct {
		input, masked string
		want          []string
	}{
		{"task_ak_123456789abc", "task_ak_1234****9abc", []string{"api_key"}},
		{"xak_live_abcd1234ef5678", "xak_live_abcd1234ef5678", []string{}},
		{"ak_123456789abc,sk-123456789abc", "ak_1234****9abc,sk-1234****9abc", []string{"api_key"}},
		{"钥ak_123456789abc🔐ak_123456789abc", "钥ak_1234****9abc🔐ak_1234****9abc", []string{"api_key"}},
	} {
		if got := Mask(tc.input); got != tc.masked {
			t.Errorf("Mask(%q) = %q, want %q", tc.input, got, tc.masked)
		}
		if got := Detect(tc.input); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Detect(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}
}
