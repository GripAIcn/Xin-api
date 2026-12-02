package postgresql

import (
	"encoding/json"
	"errors"
	"slices"
	"sort"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"Xin-api/internal/model"
)

const priceAnchor = "tier_min_input_tokens = 0 AND service_mode = 'standard'"

var ErrPlanMigrationPending = errors.New("tier pricing migration has not been enabled")

// Price group names are opaque identifiers, even if a deployment uses an ICU collation.
func priceGroupColumn(tx *gorm.DB, column string) string {
	if tx.Dialector.Name() == "postgres" {
		return column + ` COLLATE "C"`
	}
	return column
}

func planRules(tx *gorm.DB, name string) ([]model.PriceRule, error) {
	var rules []model.PriceRule
	err := tx.Table("model_prices").Where(priceGroupColumn(tx, "name")+" = ?", name).
		Order("tier_min_input_tokens, service_mode").Find(&rules).Error
	return rules, err
}

func lockPriceAnchor(tx *gorm.DB, id int64) (*model.ModelPrice, error) {
	var p model.ModelPrice
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where(priceAnchor).Take(&p, id).Error
	return &p, err
}

func sortedRules(rules []model.PriceRule) []model.PriceRule {
	rules = slices.Clone(rules)
	sort.Slice(rules, func(i, j int) bool {
		if rules[i].TierMinInputTokens != rules[j].TierMinInputTokens {
			return rules[i].TierMinInputTokens < rules[j].TierMinInputTokens
		}
		return rules[i].ServiceMode < rules[j].ServiceMode
	})
	return rules
}

// Check business values rather than row timestamps or transient IDs.
func checkExpectedPlan(tx *gorm.DB, current *model.ModelPrice, expected *model.PricePlanState) error {
	rules, err := planRules(tx, current.Name)
	if err != nil {
		return err
	}
	if expected == nil {
		if len(rules) != 1 || rules[0].CacheWriteShortPrice != nil {
			return ErrPriceChanged
		}
		return nil
	}
	if expected.Name != current.Name || expected.Currency != current.Currency || expected.Status != current.Status || model.ValidatePriceRules(expected.Rules) != nil {
		return ErrPriceChanged
	}
	have, err := json.Marshal(sortedRules(rules))
	if err != nil {
		return err
	}
	want, err := json.Marshal(sortedRules(expected.Rules))
	if err != nil {
		return err
	}
	if string(want) != string(have) {
		return ErrPriceChanged
	}
	return nil
}

// Prepare the entry price from the full rule set. Older clients use the four
// original fields and leave Rules nil to maintain a single legacy price.
func preparePlan(tx *gorm.DB, p *model.ModelPrice) error {
	if p.Rules == nil {
		return nil
	}
	if err := model.ValidatePriceRules(p.Rules); err != nil {
		return err
	}
	p.Rules = sortedRules(p.Rules)
	if (len(p.Rules) > 1 || p.Rules[0].CacheWriteShortPrice != nil) && tx.Dialector.Name() == "postgres" {
		ready, err := pricePlansEnabled(tx)
		if err != nil {
			return err
		}
		if !ready {
			return ErrPlanMigrationPending
		}
	}
	for i := range p.Rules {
		r := &p.Rules[i]
		if r.ServiceMode != "standard" {
			continue
		}
		if r.CacheCreationPrice == nil {
			r.CacheCreationPrice = r.CacheWriteShortPrice
		}
		if r.TierMinInputTokens == 0 {
			p.TierMinInputTokens = 0
			p.ServiceMode = "standard"
			p.ModeMultiplier = r.ModeMultiplier
			p.InputPrice = *r.InputPrice
			p.OutputPrice = *r.OutputPrice
			p.CachedInputPrice = *r.CachedInputPrice
			p.CacheCreationPrice = *r.CacheCreationPrice
			p.CacheWriteShortPrice = r.CacheWriteShortPrice
			p.CacheWriteLongPrice = r.CacheWriteLongPrice
		}
	}
	return nil
}

func writePlanDetails(tx *gorm.DB, p *model.ModelPrice) error {
	for _, r := range p.Rules {
		if r.TierMinInputTokens == 0 && r.ServiceMode == "standard" {
			continue
		}
		// Explicit NULL is significant for multiplier-only rows. Inserting through
		// a map also preserves a zero multiplier (a free service mode).
		if err := tx.Table("model_prices").Create(map[string]any{
			"name": p.Name, "currency": p.Currency, "status": p.Status, "tier_min_input_tokens": r.TierMinInputTokens,
			"service_mode": r.ServiceMode, "mode_multiplier": r.ModeMultiplier, "input_price": r.InputPrice,
			"output_price": r.OutputPrice, "cached_input_price": r.CachedInputPrice, "cache_creation_price": r.CacheCreationPrice,
			"cache_write_short_price": r.CacheWriteShortPrice, "cache_write_long_price": r.CacheWriteLongPrice,
			"created_at": gorm.Expr("CURRENT_TIMESTAMP"), "updated_at": gorm.Expr("CURRENT_TIMESTAMP"),
		}).Error; err != nil {
			return err
		}
	}
	return nil
}
