package skill

import (
	"encoding/json"
	"fmt"
)

// Entities 以字符串统一表示会话实体，兼容模型和旧版 Redis 记录中的数字状态码。
type Entities map[string]string

// UnmarshalJSON 先按通用 JSON 对象解码，再按模型输出的相同规则转换字段。
func (e *Entities) UnmarshalJSON(raw []byte) error {
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	*e = NonEmpty(fields)
	return nil
}

// NonEmpty 保留非空字符串、非零数字和真值，避免用空值覆盖上轮已知信息。
func NonEmpty(fields map[string]any) Entities {
	out := Entities{}
	for k, v := range fields {
		switch x := v.(type) {
		case string:
			if x != "" {
				out[k] = x
			}
		case float64:
			if x != 0 {
				out[k] = fmt.Sprint(x)
			}
		case bool:
			if x {
				out[k] = "true"
			}
		}
	}
	return out
}

// Decision 汇总本轮意图识别结果，供路由缓存和流程编排共用。
type Decision struct {
	Intent     string   `json:"intent"`     // 用户问题所属的业务类别
	Confidence float64  `json:"confidence"` // 用于判断是否需要追问的置信度
	Entities   Entities `json:"entities"`   // 本轮识别出的实体，尚未合并会话历史
	Route      []string `json:"route"`      // 该意图涉及的助手，空列表表示闲聊
}
