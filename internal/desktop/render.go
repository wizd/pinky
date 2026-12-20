package desktop

import (
	"encoding/json"
	"fmt"
	"strings"
)

const renderLinesMax = 400

// RenderTree formats an agent-desktop accessibility tree into compact text for an LLM.
func RenderTree(tree any) string {
	var lines []string
	cut := 0
	var walk func(n any, depth int)
	walk = func(n any, depth int) {
		m, ok := n.(map[string]any)
		if !ok {
			return
		}
		name := asStr(m["name"], 0)
		val := ""
		hasVal := m["value"] != nil
		if hasVal {
			val = asStr(m["value"], 0)
		}
		refID := asStr(m["ref_id"], 80)
		show := refID != "" || ((name != "" || val != "") && depth < 30)
		if show {
			if len(lines) >= renderLinesMax {
				cut++
			} else {
				var bits []string
				if hasVal && val != name {
					bits = append(bits, "value: "+quoteTrunc(val, 120))
				}
				if states, ok := m["states"].([]any); ok {
					for _, st := range states {
						s := asStr(st, 40)
						if s != "" && s != "readonly" {
							bits = append(bits, s)
						}
					}
				}
				if asBool(m["subtree_truncated"]) {
					bits = append(bits, "subtree_truncated")
				}
				if m["children_count"] != nil && m["children"] == nil {
					bits = append(bits, fmt.Sprintf("%v children", m["children_count"]))
				}
				indent := depth
				if indent > 12 {
					indent = 12
				}
				var b strings.Builder
				b.WriteString(strings.Repeat("  ", indent))
				if refID != "" {
					b.WriteString("[")
					b.WriteString(refID)
					b.WriteString("] ")
				}
				role := asStr(m["role"], 40)
				if role == "" {
					role = "?"
				}
				b.WriteString(role)
				if name != "" {
					b.WriteString(" ")
					b.WriteString(quoteTrunc(name, 80))
				}
				if len(bits) > 0 {
					b.WriteString(" (")
					b.WriteString(strings.Join(bits, ", "))
					b.WriteString(")")
				}
				lines = append(lines, b.String())
			}
		}
		if children, ok := m["children"].([]any); ok {
			nextDepth := depth
			if show {
				nextDepth++
			}
			for _, c := range children {
				walk(c, nextDepth)
			}
		}
	}
	walk(tree, 0)
	if cut > 0 {
		lines = append(lines, fmt.Sprintf("…还有 %d 个节点没列出：用 root:<ref> 往某一块里钻，或 skeleton:true 先看轮廓", cut))
	}
	return strings.Join(lines, "\n")
}

// EffectLine converts agent-desktop's disposition metadata into a concise Chinese summary.
func EffectLine(env map[string]any) string {
	if env == nil {
		return ""
	}
	ok := asBool(env["ok"])
	var disp map[string]any
	if data, isMap := env["data"].(map[string]any); isMap {
		if d, ok := data["disposition"].(map[string]any); ok {
			disp = d
		}
	}
	if disp == nil {
		if errObj, isMap := env["error"].(map[string]any); isMap {
			if d, ok := errObj["disposition"].(map[string]any); ok {
				disp = d
			}
		}
	}
	if disp == nil {
		return ""
	}
	if ok {
		switch asStr(disp["delivery"], 40) {
		case "delivered_verified":
			scope := ""
			if data, isMap := env["data"].(map[string]any); isMap {
				if det, isDet := data["details"].(map[string]any); isDet {
					if vs := asStr(det["verification_scope"], 40); vs != "" {
						scope = fmt.Sprintf("（%s）", vs)
					}
				}
			}
			return "效果：已读回验证" + scope
		case "delivered_unverified":
			return "效果：已送达，但没有读回证据——重新 snapshot 核对它变成了你要的样子没有"
		case "not_delivered":
			return "效果：本来就是这个状态，什么都没做"
		}
		return ""
	}
	if asStr(disp["retry"], 20) == "safe" {
		return "没有送达，可以按建议重试"
	}
	return "⚠️ 这一下可能已经生效了。不要直接重试，先 snapshot 看现状"
}

func renderData(cmd string, rawData any) string {
	switch cmd {
	case "snapshot":
		data, _ := rawData.(map[string]any)
		if data == nil {
			return ""
		}
		winTitle := ""
		winID := ""
		if wm, ok := data["window"].(map[string]any); ok {
			if t := asStr(wm["title"], 200); t != "" {
				winTitle = " — " + t
			}
			if id := asStr(wm["id"], 40); id != "" {
				winID = fmt.Sprintf(" [%s]", id)
			}
		}
		incomp := ""
		if c, exists := data["complete"]; exists && !asBool(c) {
			incomp = "（不完整：观察时间用完了，可以 timeout 调大或用 root 往下钻）"
		}
		refCount := 0
		if data["ref_count"] != nil {
			refCount = clampInt(data["ref_count"], 0, 1000000, 0)
		}
		head := fmt.Sprintf("# %s%s%s [snapshot %s] %d refs%s",
			asStr(data["app"], 80), winTitle, winID, asStr(data["snapshot_id"], 64), refCount, incomp)
		return head + "\n\n" + RenderTree(data["tree"])
	case "find":
		data, _ := rawData.(map[string]any)
		if data == nil {
			return "没有匹配"
		}
		var list []any
		if data["match"] != nil {
			list = []any{data["match"]}
		} else if ms, ok := data["matches"].([]any); ok {
			list = ms
		}
		if data["count"] != nil && len(list) == 0 {
			return fmt.Sprintf("命中 %v 个", data["count"])
		}
		if len(list) == 0 {
			return "没有匹配"
		}
		var lines []string
		for _, item := range list {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			valBit := ""
			if v := asStr(m["value"], 0); v != "" {
				valBit = " value: " + quoteTrunc(v, 80)
			}
			var pathParts []string
			if ps, ok := m["path"].([]any); ok {
				start := len(ps) - 3
				if start < 0 {
					start = 0
				}
				for _, p := range ps[start:] {
					pathParts = append(pathParts, asStr(p, 40))
				}
			}
			lines = append(lines, fmt.Sprintf("[%s] %s %s%s  ← %s",
				asStr(m["ref_id"], 80), asStr(m["role"], 30), quoteTrunc(asStr(m["name"], 0), 80), valBit, strings.Join(pathParts, " › ")))
		}
		return strings.Join(lines, "\n")
	case "list-windows":
		list, _ := rawData.([]any)
		if len(list) == 0 {
			return "没有窗口"
		}
		var lines []string
		for _, item := range list {
			w, ok := item.(map[string]any)
			if !ok {
				continue
			}
			minBit := ""
			if asBool(w["minimized"]) {
				minBit = " (minimized)"
			}
			focBit := ""
			if asBool(w["is_focused"]) {
				focBit = " (focused)"
			}
			blkBit := ""
			if blk := asStr(w["blocked"], 120); blk != "" {
				blkBit = "  ⛔ " + blk
			}
			lines = append(lines, fmt.Sprintf("%s  %s  %s%s%s%s",
				asStr(w["id"], 40), asStr(w["app_name"], 80), quoteTrunc(asStr(w["title"], 0), 160), minBit, focBit, blkBit))
		}
		return strings.Join(lines, "\n")
	case "list-apps":
		data, _ := rawData.(map[string]any)
		if data == nil {
			return ""
		}
		apps, _ := data["apps"].([]any)
		var lines []string
		for _, item := range apps {
			if m, ok := item.(map[string]any); ok {
				if name := asStr(m["name"], 120); name != "" {
					lines = append(lines, name)
				}
			}
		}
		return strings.Join(lines, "\n")
	case "list-notifications":
		b, err := json.MarshalIndent(rawData, "", " ")
		if err != nil {
			return ""
		}
		s := string(b)
		if len(s) > 6000 {
			return s[:6000]
		}
		return s
	default:
		data, ok := rawData.(map[string]any)
		if !ok {
			if rawData == nil {
				return ""
			}
			b, err := json.Marshal(rawData)
			if err != nil {
				return ""
			}
			s := string(b)
			if len(s) > 4000 {
				return s[:4000]
			}
			return s
		}
		keep := make(map[string]any, len(data))
		for k, v := range data {
			if k == "disposition" || k == "steps" {
				continue
			}
			if k == "details" {
				if det, isDet := v.(map[string]any); isDet {
					cp := make(map[string]any, len(det))
					for dk, dv := range det {
						if dk != "auto_wait" {
							cp[dk] = dv
						}
					}
					if len(cp) > 0 {
						keep[k] = cp
					}
					continue
				}
			}
			keep[k] = v
		}
		b, err := json.Marshal(keep)
		if err != nil || string(b) == "{}" {
			return ""
		}
		s := string(b)
		if len(s) > 4000 {
			return s[:4000]
		}
		return s
	}
}

// RenderEnvelope renders an agent-desktop JSON envelope into human/model-readable text.
func RenderEnvelope(cmd string, env map[string]any, target *RefInfo) string {
	what := cmd
	if target != nil {
		what = fmt.Sprintf("%s %s %s", cmd, target.Role, quoteTrunc(target.Name, 80))
	}
	if env == nil || !asBool(env["ok"]) {
		errObj, _ := env["error"].(map[string]any)
		code := asStr(errObj["code"], 40)
		if code == "" {
			code = "INTERNAL"
		}
		msg := asStr(errObj["message"], 600)
		var parts []string
		parts = append(parts, fmt.Sprintf("❌ %s：%s %s", what, code, msg))
		if sug := asStr(errObj["suggestion"], 400); sug != "" {
			parts = append(parts, "建议："+sug)
		}
		if eff := EffectLine(env); eff != "" {
			parts = append(parts, eff)
		}
		return strings.Join(parts, "\n")
	}
	body := renderData(cmd, env["data"])
	eff := EffectLine(env)
	head := ""
	if spec, exists := Cmds[cmd]; exists && spec.Kind == "write" {
		head = "✅ " + what
	}
	var parts []string
	for _, s := range []string{head, eff, body} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n")
}

func quoteTrunc(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) > maxRunes {
		r = r[:maxRunes]
	}
	b, _ := json.Marshal(string(r))
	return string(b)
}
