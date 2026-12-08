package model

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/placestream"
)

func TestVodCommentGatesAreScopedToVideoOwner(t *testing.T) {
	ctx := t.Context()
	mod := indexedTestDB(t)
	now := time.Now().UTC()
	const owner = "did:plc:videoowner"
	const other = "did:plc:otherowner"
	const videoURI = "at://" + owner + "/place.stream.video/3ltestvideo"
	const commentURI = "at://did:plc:viewer/place.stream.vod.comment/3lcomment"
	rec := &placestream.VodComment{
		LexiconTypeID: "place.stream.vod.comment",
		Text:          "an indexed VOD comment",
		CreatedAt:     now.Format(time.RFC3339),
		Video:         videoURI,
	}
	var buf bytes.Buffer
	require.NoError(t, rec.MarshalCBOR(&buf))
	body := buf.Bytes()
	require.NoError(t, mod.CreateVodComment(ctx, &VodComment{
		URI:            commentURI,
		CID:            "bafycomment",
		RepoRev:        "1",
		CreatedAt:      now,
		IndexedAt:      &now,
		RepoDID:        "did:plc:viewer",
		VideoURI:       videoURI,
		VideoAuthorDID: owner,
		Comment:        &body,
	}))
	gate := func(did string) *VodGate {
		return &VodGate{
			URI:           "at://" + did + "/place.stream.vod.gate/3lgate",
			CID:           "bafygate",
			RepoDID:       did,
			HiddenComment: commentURI,
		}
	}
	comments := func() []placestream.VodDefs_CommentView {
		rows, _, err := mod.GetCommentsForVideo(ctx, videoURI, 10, nil)
		require.NoError(t, err)
		return rows
	}

	require.NoError(t, mod.CreateVodGate(ctx, gate(other)))
	visible := comments()
	require.Len(t, visible, 1)
	require.Equal(t, commentURI, visible[0].Uri)
	require.NoError(t, mod.CreateVodGate(ctx, gate(owner)))
	require.Empty(t, comments())
	require.NoError(t, mod.DeleteVodGate(ctx, gate(owner).URI))
	visible = comments()
	require.Len(t, visible, 1, "the unrelated gate is still present but cannot hide the comment")
	require.Equal(t, commentURI, visible[0].Uri)
}
