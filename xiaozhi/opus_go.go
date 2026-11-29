//go:build linux && !app

package xiaozhi

import (
	"errors"
	"fmt"

	"github.com/thesyncim/gopus"
)

const maxOpusPacket = 1500

type opusEncoder struct{ enc *gopus.Encoder }

func newOpusEncoder(sampleRate, channels, bitrate, complexity int) (*opusEncoder, error) {
	enc, err := gopus.NewEncoder(gopus.EncoderConfig{
		SampleRate:  sampleRate,
		Channels:    channels,
		Application: gopus.ApplicationVoIP,
	})
	if err != nil {
		return nil, fmt.Errorf("opus 编码器创建失败：%w", err)
	}
	if err = enc.SetBitrate(bitrate); err == nil {
		err = enc.SetComplexity(complexity)
	}
	if err == nil {
		err = enc.SetBitrateMode(gopus.BitrateModeVBR)
	}
	if err == nil {
		err = enc.SetFrameSize(sampleRate * 60 / 1000)
	}
	if err == nil {
		err = enc.SetExpertFrameDuration(gopus.ExpertFrameDuration60Ms)
	}
	if err != nil {
		return nil, fmt.Errorf("opus 编码器配置失败：%w", err)
	}
	return &opusEncoder{enc: enc}, nil
}

func (e *opusEncoder) Encode(pcm []int16) ([]byte, error) {
	if e == nil || e.enc == nil {
		return nil, errors.New("编码器已关闭")
	}
	if len(pcm) == 0 {
		return nil, nil
	}
	out := make([]byte, maxOpusPacket)
	n, err := e.enc.EncodeInt16(pcm, out)
	if err != nil {
		return nil, fmt.Errorf("opus 编码失败：%w", err)
	}
	return out[:n], nil
}

func (e *opusEncoder) Close() { e.enc = nil }

type opusDecoder struct {
	dec      *gopus.Decoder
	maxFrame int
}

func newOpusDecoder(sampleRate int) (*opusDecoder, error) {
	if sampleRate <= 0 {
		sampleRate = 24000
	}
	dec, err := gopus.NewDecoder(gopus.DefaultDecoderConfig(sampleRate, 1))
	if err != nil {
		return nil, fmt.Errorf("opus 解码器创建失败：%w", err)
	}
	return &opusDecoder{dec: dec, maxFrame: sampleRate * 120 / 1000}, nil
}

func (d *opusDecoder) Decode(pkt []byte) ([]int16, error) {
	if d == nil || d.dec == nil {
		return nil, errors.New("解码器已关闭")
	}
	if len(pkt) == 0 {
		return nil, nil
	}
	out := make([]int16, d.maxFrame)
	n, err := d.dec.DecodeInt16(pkt, out)
	if err != nil {
		return nil, fmt.Errorf("opus 解码失败：%w", err)
	}
	return out[:n], nil
}

func (d *opusDecoder) Close() { d.dec = nil }
