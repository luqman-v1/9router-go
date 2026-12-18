package assessment

import (
	"regexp"
)

// Categorizer assigns capability categories, a price tier and per-category
// fitness scores, ported from OmniRoute categorizer.ts: measured traits
// (latency, probed capability flags) join model-id pattern matches, and a
// model that matches nothing at all reads as a chat model.
type Categorizer struct{}

// tierScores is a model tier's standing, 0..1.
var tierScores = map[ModelTier]float64{
	TierPremium:  1.0,
	TierBalanced: 0.67,
	TierFast:     0.5,
	TierFree:     0.0,
}

// categoryWeights is how much tier, speed, success and (a constant) cost
// factor into one category's fitness score. The numbers are OmniRoute's.
var categoryWeights = map[ModelCategory]struct{ tier, speed, success, cost float64 }{
	CategoryCoding:           {tier: 0.4, speed: 0.3, success: 0.2, cost: 0.1},
	CategoryReasoning:        {tier: 0.5, success: 0.3, speed: 0.1, cost: 0.1},
	CategoryReasoningDeep:    {tier: 0.7, success: 0.2, speed: 0.05, cost: 0.05},
	CategoryChat:             {tier: 0.2, success: 0.4, speed: 0.3, cost: 0.1},
	CategoryFast:             {tier: 0.1, success: 0.3, speed: 0.6, cost: 0},
	CategoryVision:           {tier: 0.3, success: 0.5, speed: 0.1, cost: 0.1},
	CategoryToolCall:         {tier: 0.3, success: 0.5, speed: 0.1, cost: 0.1},
	CategoryStructuredOutput: {tier: 0.3, success: 0.5, speed: 0.1, cost: 0.1},
}

// modelPattern is one model-id family: the first entry whose pattern matches
// the id decides the family's categories and tier. Order matters — the
// haiku entry must precede any sonnet-shaped generalisation, exactly as the
// TypeScript table orders them.
type modelPattern struct {
	pattern    *regexp.Regexp
	categories []ModelCategory
	tier       ModelTier
}

var modelPatterns = []modelPattern{
	{regexp.MustCompile(`(?i)opus|o[1-4]`), []ModelCategory{CategoryReasoningDeep, CategoryCoding, CategoryReasoning}, TierPremium},
	{regexp.MustCompile(`(?i)sonnet`), []ModelCategory{CategoryCoding, CategoryReasoning, CategoryChat}, TierPremium},
	{regexp.MustCompile(`(?i)haiku`), []ModelCategory{CategoryFast, CategoryCoding, CategoryChat}, TierFast},
	{regexp.MustCompile(`(?i)gpt-4|gpt-5`), []ModelCategory{CategoryCoding, CategoryReasoning, CategoryChat}, TierPremium},
	{regexp.MustCompile(`(?i)gpt-3\.5|gpt-4o-mini`), []ModelCategory{CategoryFast, CategoryChat}, TierFast},
	{regexp.MustCompile(`(?i)deepseek.*pro|deepseek.*v[3-9]`), []ModelCategory{CategoryCoding, CategoryReasoning}, TierBalanced},
	{regexp.MustCompile(`(?i)cogito`), []ModelCategory{CategoryReasoningDeep, CategoryReasoning}, TierBalanced},
	{regexp.MustCompile(`(?i)devstral|codestral`), []ModelCategory{CategoryCoding, CategoryFast}, TierBalanced},
	{regexp.MustCompile(`(?i)gemma.*(?:31|71)`), []ModelCategory{CategoryCoding, CategoryReasoning}, TierBalanced},
	{regexp.MustCompile(`(?i)gemma.*(?:4|12)`), []ModelCategory{CategoryFast, CategoryChat}, TierFast},
	{regexp.MustCompile(`(?i)gemma.*3`), []ModelCategory{CategoryFast, CategoryChat}, TierFast},
	{regexp.MustCompile(`(?i)glm`), []ModelCategory{CategoryCoding, CategoryChat}, TierBalanced},
	{regexp.MustCompile(`(?i)qwen.*72|qwen.*plus`), []ModelCategory{CategoryReasoning, CategoryCoding}, TierBalanced},
	{regexp.MustCompile(`(?i)mini|flash|nano`), []ModelCategory{CategoryFast, CategoryChat}, TierFast},
}

// CategorizeModel returns the model's capability categories.
func (Categorizer) CategorizeModel(a *ModelAssessment) []ModelCategory {
	seen := map[ModelCategory]bool{}
	var out []ModelCategory
	add := func(c ModelCategory) {
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}

	// Measured traits first.
	if a.LatencyP50 != nil && *a.LatencyP50 < 2000 {
		add(CategoryFast)
	}
	if a.SupportsVision {
		add(CategoryVision)
	}
	if a.SupportsToolCall {
		add(CategoryToolCall)
	}
	if a.SupportsStructuredOutput {
		add(CategoryStructuredOutput)
	}

	// Then the id-family match, first pattern wins.
	for _, p := range modelPatterns {
		if p.pattern.MatchString(a.ModelID) {
			for _, c := range p.categories {
				add(c)
			}
			break
		}
	}

	if len(out) == 0 {
		add(CategoryChat)
	}
	return out
}

// AssignTier returns the model's price tier from its id family.
func (Categorizer) AssignTier(a *ModelAssessment) ModelTier {
	for _, p := range modelPatterns {
		if p.pattern.MatchString(a.ModelID) {
			return p.tier
		}
	}
	return TierBalanced
}

// CalculateFitness scores one category, 0..1, from tier, measured speed and
// measured success. Cost is the constant 0.5 OmniRoute uses — this port has
// no per-token price for custom models to read.
func (c Categorizer) CalculateFitness(a *ModelAssessment, category ModelCategory) float64 {
	w, ok := categoryWeights[category]
	if !ok {
		return 0
	}
	tierScore := tierScores[a.Tier]
	speedScore := 0.5
	if a.LatencyP50 != nil {
		speedScore = 1 - float64(*a.LatencyP50)/15000
		if speedScore < 0 {
			speedScore = 0
		}
	}
	return w.tier*tierScore + w.speed*speedScore + w.success*a.SuccessRate + w.cost*0.5
}

// CalculateAllFitness scores every category the model carries, rounded to two
// decimals like the reference.
func (c Categorizer) CalculateAllFitness(a *ModelAssessment) map[ModelCategory]float64 {
	scores := make(map[ModelCategory]float64, len(a.Categories))
	for _, category := range a.Categories {
		scores[category] = round2(c.CalculateFitness(a, category))
	}
	return scores
}

func round2(f float64) float64 {
	return float64(int(f*100+0.5)) / 100
}
