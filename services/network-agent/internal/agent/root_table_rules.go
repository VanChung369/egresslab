package agent

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/VanChung369/egresslab/services/network-agent/internal/strictjson"
)

// rootTableRules reads a VM-namespace table: exactly the named inet table and one output chain, a
// priority-0 filter with policy accept, holding the rules it returns.
func rootTableRules(data []byte, table string) ([][]any, error) {
	var doc struct {
		Nftables []map[string]json.RawMessage `json:"nftables"`
	}

	if err := strictjson.RejectRepeatedKeys(data); err != nil {
		return nil, err
	}

	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse nft JSON: %w", err)
	}

	tables, chains := 0, 0
	var rules [][]any

	for _, raw := range doc.Nftables {
		if len(raw) != 1 {
			return nil, fmt.Errorf("unexpected object in table %s", table)
		}

		encoded, _ := json.Marshal(raw)

		var obj nftObject
		if err := json.Unmarshal(encoded, &obj); err != nil {
			return nil, err
		}

		switch {
		case raw["metainfo"] != nil:

		case obj.Table != nil:
			if obj.Table.Family != "inet" || obj.Table.Name != table || len(obj.Table.Flags) != 0 {
				return nil, fmt.Errorf("unexpected table %s", obj.Table.Name)
			}
			tables++

		case obj.Chain != nil:
			c := obj.Chain
			if c.Family != "inet" || c.Table != table || c.Name != "output" || c.Type != "filter" || c.Hook != "output" ||
				c.Prio == nil || *c.Prio != 0 || c.Policy != "accept" {
				return nil, fmt.Errorf("unexpected chain %s in %s", c.Name, table)
			}
			chains++

		case obj.Rule != nil:
			if obj.Rule.Family != "inet" || obj.Rule.Table != table || obj.Rule.Chain != "output" {
				return nil, fmt.Errorf("unexpected rule in %s chain %s", obj.Rule.Table, obj.Rule.Chain)
			}

			decoder := json.NewDecoder(bytes.NewReader(obj.Rule.Expr))
			decoder.UseNumber()

			var expr []any
			if err := decoder.Decode(&expr); err != nil {
				return nil, err
			}

			rules = append(rules, expr)

		default:
			return nil, fmt.Errorf("unexpected object in table %s", table)
		}
	}

	if tables != 1 || chains != 1 {
		return nil, fmt.Errorf("table %s must hold one output chain", table)
	}

	return rules, nil
}

// ruleMatches flattens the "==" matches of a rule into key -> the right operand's JSON text, so the
// number 2 and the string "2" differ, plus its verdict, which must be the last statement. Duplicate
// keys or anything else make the rule unreadable (nil, "").
func ruleMatches(expr []any) (map[string]string, string) {
	matches := map[string]string{}
	verdict := ""

	for i, element := range expr {
		statement, ok := element.(map[string]any)
		if !ok || len(statement) != 1 {
			return nil, ""
		}

		for kind, body := range statement {
			switch kind {
			case "accept", "drop":
				if i != len(expr)-1 || body != nil {
					return nil, ""
				}

				verdict = kind

			case "match":
				key, value, ok := matchOperands(body)
				if _, duplicate := matches[key]; !ok || duplicate {
					return nil, ""
				}

				matches[key] = value

			default:
				return nil, ""
			}
		}
	}

	if verdict == "" {
		return nil, ""
	}

	return matches, verdict
}

// matchOperands reads exactly {"op": "==", "left": <meta or payload>, "right": <number or string>}.
func matchOperands(body any) (string, string, bool) {
	m, ok := body.(map[string]any)
	if !ok || len(m) != 3 || m["op"] != "==" {
		return "", "", false
	}

	switch m["right"].(type) {
	case string, json.Number:
	default:
		return "", "", false
	}

	key := matchKey(m["left"])

	return key, jsonText(m["right"]), key != ""
}

// matchKey reads exactly {"meta": {"key": K}} or {"payload": {"protocol": P, "field": F}}.
func matchKey(left any) string {
	l, ok := left.(map[string]any)
	if !ok || len(l) != 1 {
		return ""
	}

	if meta, ok := l["meta"].(map[string]any); ok && len(meta) == 1 {
		if key, ok := meta["key"].(string); ok {
			return "meta:" + key
		}
	}

	if payload, ok := l["payload"].(map[string]any); ok && len(payload) == 2 {
		protocol, isString := payload["protocol"].(string)
		field, alsoString := payload["field"].(string)

		if isString && alsoString {
			return "payload:" + protocol + "." + field
		}
	}

	return ""
}

// jsonText is v as JSON: a number unquoted, a string quoted.
func jsonText(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}
