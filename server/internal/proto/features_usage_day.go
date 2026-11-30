package proto

// FeatureUsageDay announces GET /api/v1/usage/day: one calendar day's token usage, every machine's together and split
// by machine and by model, in one request (docs/server/machines.md "One day by machine and model").
const FeatureUsageDay = "usage_day"

func init() { Features = append(Features, FeatureUsageDay) }
