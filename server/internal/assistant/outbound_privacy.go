package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	outboundPrivacyKey = "assistant.outbound_privacy"
	privacyCombined    = "rules_and_model"
	privacyRules       = "rules_only"
	privacyModel       = "model_only"
)

// Include plausible identifiers even when they could be order numbers or test data.
var outboundPrivacySignals = lazyre.New("(?i)" + strings.Join([]string{
	// National IDs, long account/card numbers and common mobile number formats.
	`\b[0-9](?:[ .-]?[0-9]){16}[ .-]?[0-9x]\b`,
	`\b[0-9](?:[ .-]?[0-9]){12,18}\b`,
	`\b1[3-9](?:[ .-]?[0-9]){9}\b`,
	`\+\d(?:[ .-]?(?:\d|\(\d{2,4}\))){7,14}\b`,
	`(?:\(\d{3}\)|\b\d{3})[ .-]?\d{3}[ .-]?\d{4}\b`,
	`\b\d{3}-\d{2}-\d{4}\b`,
	// Fields that identify a particular document, account or medical record.
	`\b(?:medical records?|patient records?|medical diagnosis|lab results?|prescription|passport number|national id number|social security number|bank account number|routing number)\b`,
	`病历|病歷|诊断书|診斷書|检验报告|檢驗報告|处方|處方|身份证号|身份證號|护照号码|護照號碼|银行卡号|銀行卡號|マイナンバー|診療記録|処方箋`, // i18n-ignore: matches words in an outgoing message
	// Transfer terms must be accompanied by an amount-like value.
	`(?:转账|轉帳|汇款|匯款|振込|wire transfer|bank transfer|remittance)[^\n]{0,24}[0-9一二三四五六七八九十百千万萬]`, // i18n-ignore: matches words in an outgoing message
	`[0-9一二三四五六七八九十百千万萬][^\n]{0,24}(?:转账|轉帳|汇款|匯款|振込|wire transfer|bank transfer|remittance)`, // i18n-ignore: matches words in an outgoing message
}, "|"))

func validOutboundPrivacyMode(mode string) bool {
	return mode == privacyCombined || mode == privacyRules || mode == privacyModel
}

func (s *Service) outboundPrivacyMode(ctx context.Context) (string, error) {
	mode := privacyCombined
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, outboundPrivacyKey, &mode); err != nil {
			return "", err
		}
	}
	if !validOutboundPrivacyMode(mode) {
		return "", errors.New("invalid stored outbound privacy mode")
	}
	return mode, nil
}

func (s *Service) setOutboundPrivacy(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var mode string
	if json.Unmarshal(raw, &mode) != nil || !validOutboundPrivacyMode(mode) {
		return nil, errors.New("outbound privacy mode must be rules_only, model_only or rules_and_model")
	}
	before, err := s.outboundPrivacyMode(ctx)
	if err != nil {
		return nil, err
	}
	if before == mode {
		return &ownChange{summary: "Outbound privacy screening is unchanged."}, nil
	}
	return &ownChange{
		decisionClass: proto.DecisionOwnerKnows,
		cardText:      func(l i18n.Lang) string { return outboundPrivacyChange(l, before, mode) },
		apply: func(ctx context.Context) (string, error) {
			if st := s.store(); st != nil {
				return mode, st.PutSetting(ctx, outboundPrivacyKey, mode)
			}
			return "", errors.New("outbound privacy screening needs persistent settings")
		},
	}, nil
}

func outboundPrivacyChange(l i18n.Lang, before, after string) string {
	return i18n.T(l, "assistant-outbound.privacy_change", i18n.Args{
		"before": i18n.T(l, "assistant-outbound."+before), "after": i18n.T(l, "assistant-outbound."+after),
	})
}

// outboundPrivacyNeedsOwner is a content screen for sends that already have an
// authorization. It can require current owner consent, never grant permission to send.
func (s *Service) outboundPrivacyNeedsOwner(ctx context.Context, text string) (confirm bool) {
	mode, err := s.outboundPrivacyMode(ctx)
	result := "settings_unavailable"
	defer func() {
		s.logf("outbound privacy: mode=%s result=%s owner_confirmation=%t", mode, result, confirm)
	}()
	if err != nil {
		return true
	}
	if strings.TrimSpace(text) == "" {
		result = "empty"
		return false
	}
	if mode != privacyModel {
		normalized := strings.Map(func(r rune) rune {
			if r >= '！' && r <= '～' {
				return r - '！' + '!'
			}
			return r
		}, html.UnescapeString(text))
		hit := outboundPrivacySignals.MatchString(normalized)
		if !hit {
			result = "rules_clear"
			return false
		}
		if mode == privacyRules {
			result = "rules_match"
			return true
		}
	}

	result = "model_uncertain"
	// Never clear a send based on a clipped excerpt or fall back to another turn.
	if len(text) > maxOutboundMessageBytes || s.noInfoTag {
		return true
	}
	modelCtx, cancel := context.WithTimeout(ctx, infoTagExitTimeout)
	defer cancel()
	var out struct {
		Categories []string `json:"categories"`
	}
	err = s.purposeModel(purposeInfoTag).JSON(modelCtx,
		prompts.RenderInfoTag(prompts.InfoTag{Outbound: true}), text, &out)
	if err != nil || modelCtx.Err() != nil || out.Categories == nil {
		return true
	}
	categories, known := normalCategories(out.Categories)
	if !known {
		return true
	}
	if len(categories) > 0 {
		result = "model_sensitive"
		return true
	}
	result = "model_clear"
	return false
}
