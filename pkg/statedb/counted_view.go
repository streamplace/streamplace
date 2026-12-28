package statedb

import (
	"context"
	"slices"
	"time"

	"gorm.io/gorm/clause"
)

// CountedView is one playback session counted toward a video's views, credited
// to the first node of the station to report it. The primary key is what keeps
// a session that several nodes see from being counted twice.
type CountedView struct {
	SID         string    `gorm:"column:sid;primaryKey"`
	VideoURI    string    `gorm:"column:video_uri;primaryKey;index:idx_counted_views_window,priority:3"`
	Reporter    string    `gorm:"column:reporter;index:idx_counted_views_window,priority:1"`
	WindowStart time.Time `gorm:"column:window_start;index:idx_counted_views_window,priority:2"`
}

func (CountedView) TableName() string { return "counted_views" }

// countedViewBatch keeps each statement under the databases' parameter limits.
const countedViewBatch = 500

// AddCountedViews stores the sessions not counted before; the rest keep the
// node and window they were first credited to.
func (state *StatefulDB) AddCountedViews(ctx context.Context, views []CountedView) error {
	if len(views) == 0 {
		return nil
	}
	return state.DB.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(views, countedViewBatch).Error
}

// CountViews is how many of a video's sessions are credited to reporter in the
// window starting at windowStart.
func (state *StatefulDB) CountViews(ctx context.Context, reporter, videoURI string, windowStart time.Time) (int64, error) {
	var n int64
	err := state.DB.WithContext(ctx).Model(&CountedView{}).
		Where("reporter = ? AND window_start = ? AND video_uri = ?", reporter, windowStart.UTC(), videoURI).
		Count(&n).Error
	return n, err
}

// CountedViewWindows lists the distinct (VideoURI, WindowStart) pairs reporter
// has sessions in, from since on.
func (state *StatefulDB) CountedViewWindows(ctx context.Context, reporter string, since time.Time) ([]CountedView, error) {
	var out []CountedView
	err := state.DB.WithContext(ctx).Distinct("video_uri", "window_start").
		Where("reporter = ? AND window_start >= ?", reporter, since.UTC()).
		Find(&out).Error
	return out, err
}

// FindCountedViews returns the counted views of the given sessions.
func (state *StatefulDB) FindCountedViews(ctx context.Context, sids []string) ([]CountedView, error) {
	var out []CountedView
	for batch := range slices.Chunk(sids, countedViewBatch) {
		var rows []CountedView
		if err := state.DB.WithContext(ctx).Where("sid IN ?", batch).Find(&rows).Error; err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	return out, nil
}

// ViewCountWindow records which node publishes an aggregation window's records.
// Every node has its own server repo, so a re-run on another node would publish
// a second copy of the window beside the first instead of replacing it.
type ViewCountWindow struct {
	WindowStart time.Time `gorm:"column:window_start;primaryKey"`
	WindowEnd   time.Time `gorm:"column:window_end;primaryKey"`
	Reporter    string    `gorm:"column:reporter;not null"`
}

func (ViewCountWindow) TableName() string { return "view_count_windows" }

// ClaimViewCountWindow makes reporter the window's publisher unless it already
// has one, and returns whoever that is.
func (state *StatefulDB) ClaimViewCountWindow(ctx context.Context, start, end time.Time, reporter string) (string, error) {
	db := state.DB.WithContext(ctx)
	row := ViewCountWindow{WindowStart: start.UTC(), WindowEnd: end.UTC(), Reporter: reporter}
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
		return "", err
	}
	var owner ViewCountWindow
	err := db.Where("window_start = ? AND window_end = ?", row.WindowStart, row.WindowEnd).First(&owner).Error
	return owner.Reporter, err
}

// PruneCountedViews drops counted sessions and window claims from before t.
func (state *StatefulDB) PruneCountedViews(ctx context.Context, t time.Time) error {
	db := state.DB.WithContext(ctx)
	if err := db.Where("window_start < ?", t.UTC()).Delete(&CountedView{}).Error; err != nil {
		return err
	}
	return db.Where("window_start < ?", t.UTC()).Delete(&ViewCountWindow{}).Error
}
