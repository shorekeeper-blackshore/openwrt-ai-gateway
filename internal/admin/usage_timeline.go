package admin

// UsageTimeline lists every visible bucket in chronological order, even when a
// bucket has no rows. Ranges of up to three local dates use hourly buckets;
// UnavailableBuckets distinguishes missing hourly history from zero usage.
type UsageTimeline struct {
	Granularity        string             `json:"granularity"`
	Buckets            []string           `json:"buckets"`
	UnavailableBuckets []string           `json:"unavailable_buckets,omitempty"`
	Rows               []UsageTimelineRow `json:"rows"`
}

type UsageTimelineRow struct {
	Time        string `json:"time"`
	KeyID       string `json:"key_id"`
	KeyName     string `json:"key_name"`
	Model       string `json:"model"`        // empty when unattributed
	TotalTokens string `json:"total_tokens"` // decimal, without JSON number precision loss
}
