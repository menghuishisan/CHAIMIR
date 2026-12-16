package contracts

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"chaimir/pkg/jsonvalue"
)

type TheoryKind string

const (
	theorySingleChoice   TheoryKind = "single_choice"
	theoryMultipleChoice TheoryKind = "multiple_choice"
	theoryFillBlank      TheoryKind = "fill_blank"
	theoryTrueFalse      TheoryKind = "true_false"
	TheoryShortAnswer               = "short_answer"
)

// TheoryFace 只声明公开的理论题作答格式，标准答案独立解码。
type TheoryFace struct {
	Kind       TheoryKind `json:"q_type"`
	Options    []string   `json:"options,omitempty"`
	BlankCount int        `json:"blank_count,omitempty"`
	MaxScore   int32      `json:"max_score"`
}

func DecodeTheoryFace(body map[string]any) (TheoryFace, error) {
	var d TheoryFace
	if err := decodeTheory(body, &d); err != nil {
		return TheoryFace{}, err
	}
	return d, d.validate()
}

func decodeTheory(body map[string]any, dst any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encode theory definition: %w", err)
	}
	if err := jsonvalue.Decode(raw, dst); err != nil {
		return fmt.Errorf("decode theory definition: %w", err)
	}
	return nil
}

func (d TheoryFace) validate() error {
	if d.MaxScore <= 0 {
		return fmt.Errorf("theory max_score must be positive")
	}
	switch d.Kind {
	case theorySingleChoice, theoryMultipleChoice:
		if len(d.Options) < 2 {
			return fmt.Errorf("choice question requires options")
		}
		seen := make(map[string]bool, len(d.Options))
		for _, option := range d.Options {
			if strings.TrimSpace(option) == "" || strings.TrimSpace(option) != option || seen[option] {
				return fmt.Errorf("choice options must be unique nonempty trimmed text")
			}
			seen[option] = true
		}
		if d.BlankCount != 0 {
			return fmt.Errorf("choice question cannot declare blank_count")
		}
	case theoryFillBlank:
		if d.BlankCount <= 0 || len(d.Options) > 0 {
			return fmt.Errorf("fill question requires positive blank_count and no options")
		}
	case theoryTrueFalse, TheoryShortAnswer:
		if len(d.Options) > 0 || d.BlankCount != 0 {
			return fmt.Errorf("nonchoice question cannot declare options or blank_count")
		}
	default:
		return fmt.Errorf("unsupported theory q_type %q", d.Kind)
	}
	return nil
}

// TheoryKey 的答案只随内部判题快照传递。公开序列化只包含题面。
type TheoryKey struct {
	TheoryFace
	answer   any
	Expected []string `json:"-"`
}

func DecodeTheoryKey(body map[string]any) (TheoryKey, error) {
	var d struct {
		TheoryFace
		Answer any `json:"answer"`
	}
	if err := decodeTheory(body, &d); err != nil {
		return TheoryKey{}, err
	}
	if err := d.validate(); err != nil {
		return TheoryKey{}, err
	}
	answer, err := d.normalize(d.Answer, false)
	if err != nil {
		return TheoryKey{}, fmt.Errorf("invalid private theory answer: %w", err)
	}
	return TheoryKey{TheoryFace: d.TheoryFace, answer: d.Answer, Expected: answer}, nil
}

// Expectation 仅用于构造内部判题快照，保留答案原始类型。
func (d TheoryKey) Expectation() map[string]any {
	answer := d.answer
	if values, ok := answer.([]any); ok {
		answer = slices.Clone(values)
	}
	out := map[string]any{"answer": answer, "q_type": string(d.Kind), "max_score": d.MaxScore}
	if len(d.Options) > 0 {
		out["options"] = slices.Clone(d.Options)
	}
	if d.BlankCount > 0 {
		out["blank_count"] = d.BlankCount
	}
	return out
}

func (d TheoryFace) StudentAnswer(value any) ([]string, error) {
	return d.normalize(value, true)
}

func (d TheoryFace) normalize(value any, allowEmpty bool) ([]string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode theory response: %w", err)
	}
	if string(raw) == "null" {
		if allowEmpty {
			return nil, nil
		}
		return nil, fmt.Errorf("theory answer is missing")
	}
	switch d.Kind {
	case theorySingleChoice, TheoryShortAnswer:
		var answer string
		if err := jsonvalue.Decode(raw, &answer); err != nil {
			return nil, fmt.Errorf("theory answer must be text: %w", err)
		}
		answer = strings.TrimSpace(answer)
		if answer == "" {
			if allowEmpty {
				return nil, nil
			}
			return nil, fmt.Errorf("theory answer is empty")
		}
		if d.Kind == theorySingleChoice && !slices.Contains(d.Options, answer) {
			return nil, fmt.Errorf("choice answer is not a declared option")
		}
		return []string{answer}, nil
	case theoryTrueFalse:
		var answer bool
		if err := jsonvalue.Decode(raw, &answer); err != nil {
			return nil, fmt.Errorf("judgment answer must be boolean: %w", err)
		}
		return []string{strconv.FormatBool(answer)}, nil
	case theoryMultipleChoice, theoryFillBlank:
		var values []*string
		if err := jsonvalue.Decode(raw, &values); err != nil {
			return nil, fmt.Errorf("theory answer must be text array: %w", err)
		}
		if d.Kind == theoryFillBlank && len(values) != d.BlankCount {
			return nil, fmt.Errorf("fill answer count differs from blank_count")
		}
		if len(values) == 0 && !allowEmpty {
			return nil, fmt.Errorf("theory answer is empty")
		}
		answers := make([]string, len(values))
		seen := make(map[string]bool, len(values))
		for i, value := range values {
			if value == nil {
				return nil, fmt.Errorf("theory answer array must contain only strings")
			}
			answer := strings.TrimSpace(*value)
			if answer == "" && !allowEmpty {
				return nil, fmt.Errorf("theory answer contains empty text")
			}
			if d.Kind == theoryMultipleChoice {
				if !slices.Contains(d.Options, answer) || seen[answer] {
					return nil, fmt.Errorf("multiple choice contains invalid or repeated option")
				}
				seen[answer] = true
			}
			answers[i] = answer
		}
		if d.Kind == theoryMultipleChoice {
			slices.Sort(answers)
		}
		return answers, nil
	default:
		return nil, fmt.Errorf("unsupported theory q_type %q", d.Kind)
	}
}
