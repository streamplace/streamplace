package spxrpc

import (
	"context"
	"net/http"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/placestream"
)

func TestCreatePinValidatesLivestreamScope(t *testing.T) {
	const streamer = "did:plc:ho26ynsdw2ey7l56xx4owjzd"
	const msgURI = "at://" + streamer + "/place.stream.chat.message/msg1"
	s := &Server{}

	for _, tc := range []struct {
		name       string
		livestream string
	}{
		{"empty", ""},
		{"not an AT-URI", "not-a-uri"},
		{"wrong collection", "at://" + streamer + "/place.stream.chat.message/ls1"},
		{"missing rkey", "at://" + streamer + "/place.stream.livestream/"},
		{"other streamer", "at://did:plc:z72i7hdynmk6r22z27h6tvur/place.stream.livestream/ls1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.handlePlaceStreamModerationCreatePin(context.Background(), &placestream.ModerationCreatePin_Input{
				Streamer:   streamer,
				MessageUri: msgURI,
				Livestream: &tc.livestream,
			})
			var httpErr *echo.HTTPError
			require.ErrorAs(t, err, &httpErr)
			require.Equal(t, http.StatusBadRequest, httpErr.Code)
		})
	}

	require.NoError(t, validateLivestreamATURI("at://"+streamer+"/place.stream.livestream/ls1", streamer))
}
