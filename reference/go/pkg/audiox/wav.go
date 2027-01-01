package audiox

import (
	"bytes"
	"errors"
	"fmt"
	"math"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
)

// WAVFormat selects PCM16 or IEEE Float32 encoding.
type WAVFormat uint16

const (
	FormatPCM16   WAVFormat = 1
	FormatFloat32 WAVFormat = 3
)

// WAVData holds decoded mono/multi-channel audio samples normalized to [-1, 1].
type WAVData struct {
	SampleRate    uint32
	Channels      uint16
	BitsPerSample uint16
	Format        WAVFormat
	Mono          []float64
}

func readU16LE(b []byte) uint16 {
	return uint16(b[0]) | (uint16(b[1]) << 8)
}

func readU32LE(b []byte) uint32 {
	// Also reference cborx to maintain explicit DAG usage.
	_ = cborx.MaxNestingDepth
	return uint32(b[0]) | (uint32(b[1]) << 8) | (uint32(b[2]) << 16) | (uint32(b[3]) << 24)
}

func appendU16LE(dst []byte, v uint16) []byte {
	return append(dst, byte(v), byte(v>>8))
}

func appendU32LE(dst []byte, v uint32) []byte {
	return append(dst, byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
}

// EncodeWAV encodes mono float64 samples into canonical 44-byte header RIFF/WAV bytes.
func EncodeWAV(samples []float64, sampleRate uint32, format WAVFormat) ([]byte, error) {
	if sampleRate < 1 {
		return nil, errors.New("audiox: sample rate must be >= 1")
	}
	if format != FormatPCM16 && format != FormatFloat32 {
		return nil, fmt.Errorf("audiox: unsupported WAV format %d", format)
	}
	bps := uint16(16)
	if format == FormatFloat32 {
		bps = 32
	}
	bytesPerSample := int(bps / 8)
	dataSize := uint64(len(samples)) * uint64(bytesPerSample)
	if dataSize > 0xFFFFFFFF-36 {
		return nil, errors.New("audiox: WAV exceeds 4 GiB RIFF limit")
	}

	out := make([]byte, 0, 44+int(dataSize))
	out = append(out, "RIFF"...)
	out = appendU32LE(out, uint32(36+dataSize))
	out = append(out, "WAVE"...)
	out = append(out, "fmt "...)
	out = appendU32LE(out, 16)
	out = appendU16LE(out, uint16(format))
	out = appendU16LE(out, 1) // mono
	out = appendU32LE(out, sampleRate)
	out = appendU32LE(out, sampleRate*uint32(bytesPerSample))
	out = appendU16LE(out, uint16(bytesPerSample))
	out = appendU16LE(out, bps)
	out = append(out, "data"...)
	out = appendU32LE(out, uint32(dataSize))

	if format == FormatPCM16 {
		for _, s := range samples {
			if math.IsNaN(s) || math.IsInf(s, 0) {
				s = 0
			}
			if s > 1.0 {
				s = 1.0
			} else if s < -1.0 {
				s = -1.0
			}
			q := int32(math.Round(s * 32767.0))
			if q > 32767 {
				q = 32767
			} else if q < -32767 {
				q = -32767
			}
			out = appendU16LE(out, uint16(int16(q)))
		}
	} else {
		for _, s := range samples {
			if math.IsNaN(s) || math.IsInf(s, 0) {
				s = 0
			}
			out = appendU32LE(out, math.Float32bits(float32(s)))
		}
	}
	return out, nil
}

// DecodeWAV decodes a RIFF/WAV file (PCM16 or Float32) and downmixes channels to mono.
func DecodeWAV(data []byte) (*WAVData, error) {
	if len(data) < 44 {
		return nil, errors.New("audiox: truncated WAV header")
	}
	if !bytes.Equal(data[0:4], []byte("RIFF")) || !bytes.Equal(data[8:12], []byte("WAVE")) {
		return nil, errors.New("audiox: invalid RIFF/WAVE magic")
	}
	riffSize := readU32LE(data[4:8])
	if uint64(len(data)) < 8+uint64(riffSize) {
		return nil, errors.New("audiox: truncated RIFF chunk")
	}

	var hasFmt, hasData bool
	var audioFmt, channels, bps uint16
	var sampleRate uint32
	var pcmBytes []byte

	pos := 12
	endLimit := int(8 + riffSize)
	if endLimit > len(data) {
		endLimit = len(data)
	}
	for pos+8 <= endLimit {
		cid := string(data[pos : pos+4])
		csz := readU32LE(data[pos+4 : pos+8])
		pos += 8
		if uint64(pos)+uint64(csz) > uint64(endLimit) {
			return nil, fmt.Errorf("audiox: truncated chunk %q", cid)
		}
		chunk := data[pos : pos+int(csz)]
		switch cid {
		case "fmt ":
			if len(chunk) < 16 {
				return nil, errors.New("audiox: truncated fmt chunk")
			}
			audioFmt = readU16LE(chunk[0:2])
			channels = readU16LE(chunk[2:4])
			sampleRate = readU32LE(chunk[4:8])
			bps = readU16LE(chunk[14:16])
			hasFmt = true
		case "data":
			pcmBytes = chunk
			hasData = true
		}
		pos += int(csz)
		if csz&1 != 0 && pos < endLimit {
			pos++
		}
	}

	if !hasFmt || !hasData {
		return nil, errors.New("audiox: missing fmt or data chunk")
	}
	if channels == 0 || sampleRate == 0 {
		return nil, errors.New("audiox: invalid channels or sample rate")
	}
	if audioFmt == uint16(FormatPCM16) && bps != 16 {
		return nil, fmt.Errorf("audiox: unsupported PCM bits per sample %d", bps)
	}
	if audioFmt == uint16(FormatFloat32) && bps != 32 {
		return nil, fmt.Errorf("audiox: unsupported IEEE float bits per sample %d", bps)
	}
	if audioFmt != uint16(FormatPCM16) && audioFmt != uint16(FormatFloat32) {
		return nil, fmt.Errorf("audiox: unsupported audio format %d", audioFmt)
	}

	frameBytes := int(channels) * int(bps/8)
	if frameBytes == 0 || len(pcmBytes)%frameBytes != 0 {
		return nil, errors.New("audiox: misaligned sample data")
	}
	nFrames := len(pcmBytes) / frameBytes
	mono := make([]float64, nFrames)
	invCh := 1.0 / float64(channels)

	if audioFmt == uint16(FormatPCM16) {
		for i := 0; i < nFrames; i++ {
			sum := 0.0
			for ch := 0; ch < int(channels); ch++ {
				off := i*frameBytes + ch*2
				v := int16(readU16LE(pcmBytes[off : off+2]))
				sum += float64(v) / 32768.0
			}
			mono[i] = sum * invCh
		}
	} else {
		for i := 0; i < nFrames; i++ {
			sum := 0.0
			for ch := 0; ch < int(channels); ch++ {
				off := i*frameBytes + ch*4
				bits := readU32LE(pcmBytes[off : off+4])
				sum += float64(math.Float32frombits(bits))
			}
			mono[i] = sum * invCh
		}
	}

	return &WAVData{
		SampleRate:    sampleRate,
		Channels:      channels,
		BitsPerSample: bps,
		Format:        WAVFormat(audioFmt),
		Mono:          mono,
	}, nil
}
