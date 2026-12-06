package media

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"sync"
	"testing"
	"time"

	dtlsElliptic "github.com/pion/dtls/v4/pkg/crypto/elliptic"
	"github.com/pion/dtls/v4/pkg/protocol"
	"github.com/pion/webrtc/v5"
	"github.com/stretchr/testify/require"
)

func TestWebRTCUsesP384CertificateAndPostQuantumDTLS(t *testing.T) {
	connectPeers := func(t *testing.T, offererAPI, answererAPI *webrtc.API, offererCfg, answererCfg webrtc.Configuration) (offerer, answerer *webrtc.PeerConnection, err error) {
		t.Helper()
		offerer, err = offererAPI.NewPeerConnection(offererCfg)
		require.NoError(t, err)
		t.Cleanup(func() { _ = offerer.Close() })
		answerer, err = answererAPI.NewPeerConnection(answererCfg)
		require.NoError(t, err)
		t.Cleanup(func() { _ = answerer.Close() })

		_, err = offerer.CreateDataChannel("probe", nil)
		require.NoError(t, err)

		offererConnected := make(chan struct{})
		answererConnected := make(chan struct{})
		failed := make(chan struct{}, 2)
		var offererOnce, answererOnce sync.Once
		offerer.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
			switch s {
			case webrtc.PeerConnectionStateConnected:
				offererOnce.Do(func() { close(offererConnected) })
			case webrtc.PeerConnectionStateFailed:
				select {
				case failed <- struct{}{}:
				default:
				}
			}
		})
		answerer.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
			switch s {
			case webrtc.PeerConnectionStateConnected:
				answererOnce.Do(func() { close(answererConnected) })
			case webrtc.PeerConnectionStateFailed:
				select {
				case failed <- struct{}{}:
				default:
				}
			}
		})

		offer, err := offerer.CreateOffer(nil)
		require.NoError(t, err)
		offerGathered := webrtc.GatheringCompletePromise(offerer)
		require.NoError(t, offerer.SetLocalDescription(offer))
		<-offerGathered

		require.NoError(t, answerer.SetRemoteDescription(*offerer.LocalDescription()))
		answer, err := answerer.CreateAnswer(nil)
		require.NoError(t, err)
		answerGathered := webrtc.GatheringCompletePromise(answerer)
		require.NoError(t, answerer.SetLocalDescription(answer))
		<-answerGathered

		require.NoError(t, offerer.SetRemoteDescription(*answerer.LocalDescription()))

		timeout := time.After(10 * time.Second)
		for _, ch := range []chan struct{}{offererConnected, answererConnected} {
			select {
			case <-ch:
			case <-failed:
				return offerer, answerer, webrtc.ErrConnectionClosed
			case <-timeout:
				return offerer, answerer, webrtc.ErrConnectionClosed
			}
		}
		return offerer, answerer, nil
	}

	t.Run("PQ DTLS 1.3 peer connects and presents P-384 certificate", func(t *testing.T) {
		serverAPI, baseCfg, err := newWebRTCAPI(VideoH264)
		require.NoError(t, err)
		serverCfg, err := NewWebRTCConfig(baseCfg)
		require.NoError(t, err)
		serverCfg.ICEServers = nil

		clientSettings := webrtc.SettingEngine{}
		clientSettings.SetDTLSMinVersion(protocol.Version1_3)
		clientSettings.SetDTLSMaxVersion(protocol.Version1_3)
		clientSettings.SetDTLSEllipticCurves(dtlsElliptic.X25519MLKEM768)
		clientAPI := webrtc.NewAPI(webrtc.WithSettingEngine(clientSettings))
		clientCfg, err := NewWebRTCConfig(webrtc.Configuration{})
		require.NoError(t, err)

		client, server, err := connectPeers(t, clientAPI, serverAPI, clientCfg, serverCfg)
		require.NoError(t, err)
		require.Contains(t, server.LocalDescription().SDP, "a=setup:passive")

		// Verify the server certificate observed by the client is ECDSA P-384.
		rawCert := client.SCTP().Transport().GetRemoteCertificate()
		require.NotEmpty(t, rawCert)
		cert, err := x509.ParseCertificate(rawCert)
		require.NoError(t, err)
		ecPub, ok := cert.PublicKey.(*ecdsa.PublicKey)
		require.True(t, ok, "expected ECDSA WebRTC certificate, got %T", cert.PublicKey)
		require.Equal(t, elliptic.P384(), ecPub.Curve)
	})

	t.Run("DTLS 1.2 peer with P-384 connects via P-384 fallback", func(t *testing.T) {
		serverAPI, baseCfg, err := newWebRTCAPI(VideoH264)
		require.NoError(t, err)
		serverCfg, err := NewWebRTCConfig(baseCfg)
		require.NoError(t, err)
		serverCfg.ICEServers = nil

		clientSettings := webrtc.SettingEngine{}
		clientSettings.SetDTLSMinVersion(protocol.Version1_2)
		clientSettings.SetDTLSMaxVersion(protocol.Version1_2)
		clientSettings.SetDTLSEllipticCurves(dtlsElliptic.X25519, dtlsElliptic.P256, dtlsElliptic.P384)
		clientAPI := webrtc.NewAPI(webrtc.WithSettingEngine(clientSettings))

		_, _, err = connectPeers(t, clientAPI, serverAPI, webrtc.Configuration{}, serverCfg)
		require.NoError(t, err)
	})

	t.Run("peer offering only bare 256-bit curves is rejected", func(t *testing.T) {
		serverAPI, baseCfg, err := newWebRTCAPI(VideoH264)
		require.NoError(t, err)
		serverCfg, err := NewWebRTCConfig(baseCfg)
		require.NoError(t, err)
		serverCfg.ICEServers = nil

		clientSettings := webrtc.SettingEngine{}
		clientSettings.SetDTLSEllipticCurves(dtlsElliptic.X25519, dtlsElliptic.P256)
		clientAPI := webrtc.NewAPI(webrtc.WithSettingEngine(clientSettings))

		_, _, err = connectPeers(t, clientAPI, serverAPI, webrtc.Configuration{}, serverCfg)
		require.Error(t, err)
	})
}
