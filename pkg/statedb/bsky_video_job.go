package statedb

import "time"

// BskyVideoJob is both a pollable upload result and the usage ledger. Never
// persist the delegated uploadBlob bearer token with it.
type BskyVideoJob struct {
	ID         string    `gorm:"primaryKey"`
	DID        string    `gorm:"column:did;uniqueIndex:bsky_video_input;index:bsky_video_usage,priority:1"`
	Digest     *string   `gorm:"uniqueIndex:bsky_video_input"`
	ChargedAt  time.Time `gorm:"index:bsky_video_usage,priority:2"`
	Attempts   int64
	InputBytes int64
	State      string
	Progress   int
	Blob       string
	Error      string
}
