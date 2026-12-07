//go:build windows

package main

import (
	"encoding/binary"
	"fmt"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Microphone capture with the classic waveIn API: 16 kHz, mono, 16-bit PCM.

const (
	sampleRate = 16000
	bufMs      = 100
	numBufs    = 10
	bufBytes   = sampleRate * 2 * bufMs / 1000 // 3200 bytes = 100 ms
	hdrSize    = unsafe.Sizeof(waveHdr{})
)

type recorder struct {
	hwi    uintptr
	ev     windows.Handle
	mem    uintptr
	hdrs   [numBufs]*waveHdr
	data   [numBufs][]byte
	stopCh chan struct{}
	doneCh chan []byte
}

func startRecorder() (*recorder, error) {
	ev, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		return nil, err
	}
	r := &recorder{ev: ev, stopCh: make(chan struct{}), doneCh: make(chan []byte, 1)}
	wf := waveFormatEx{
		FormatTag: WAVE_FORMAT_PCM, Channels: 1, SamplesPerSec: sampleRate,
		AvgBytesPerSec: sampleRate * 2, BlockAlign: 2, BitsPerSample: 16,
	}
	rc, _, _ := pWaveInOpen.Call(uintptr(unsafe.Pointer(&r.hwi)), WAVE_MAPPER,
		uintptr(unsafe.Pointer(&wf)), uintptr(ev), 0, CALLBACK_EVENT)
	if rc != 0 {
		windows.CloseHandle(ev)
		return nil, fmt.Errorf("could not open the microphone (waveInOpen error %d). Check that a mic is connected and that microphone access for desktop apps is allowed in Windows privacy settings", rc)
	}
	// Headers and buffers live in memory Windows owns, so the Go GC never touches them.
	total := uintptr(numBufs) * (hdrSize + bufBytes)
	r.mem, err = windows.VirtualAlloc(0, total, windows.MEM_COMMIT|windows.MEM_RESERVE, windows.PAGE_READWRITE)
	if err != nil {
		pWaveInClose.Call(r.hwi)
		windows.CloseHandle(ev)
		return nil, err
	}
	base := ptrAt(r.mem)
	for i := 0; i < numBufs; i++ {
		h := (*waveHdr)(unsafe.Add(base, uintptr(i)*hdrSize))
		d := unsafe.Add(base, uintptr(numBufs)*hdrSize+uintptr(i)*bufBytes)
		h.Data = uintptr(d)
		h.BufferLength = bufBytes
		r.hdrs[i] = h
		r.data[i] = unsafe.Slice((*byte)(d), bufBytes)
		pWaveInPrepareHeader.Call(r.hwi, uintptr(unsafe.Pointer(h)), hdrSize)
		pWaveInAddBuffer.Call(r.hwi, uintptr(unsafe.Pointer(h)), hdrSize)
	}
	if rc, _, _ := pWaveInStart.Call(r.hwi); rc != 0 {
		r.release()
		return nil, fmt.Errorf("could not start the microphone (waveInStart error %d)", rc)
	}
	go r.loop()
	return r, nil
}

// micLevel is the latest 100 ms peak (0-32767), read by the pill animation.
var micLevel atomic.Int32

func (r *recorder) loop() {
	defer micLevel.Store(0)
	pcm := make([]byte, 0, sampleRate*2*10)
	next := 0
	for {
		windows.WaitForSingleObject(r.ev, 50)
		stopping := false
		select {
		case <-r.stopCh:
			stopping = true
		default:
		}
		if stopping {
			pWaveInReset.Call(r.hwi) // returns every queued buffer marked done
			for i := 0; i < numBufs; i++ {
				idx := (next + i) % numBufs
				h := r.hdrs[idx]
				if atomic.LoadUint32(&h.Flags)&WHDR_DONE != 0 {
					pcm = append(pcm, r.data[idx][:h.BytesRecorded]...)
				}
			}
			r.release()
			r.doneCh <- pcm
			return
		}
		for i := 0; i < numBufs; i++ {
			h := r.hdrs[next]
			if atomic.LoadUint32(&h.Flags)&WHDR_DONE == 0 {
				break
			}
			chunk := r.data[next][:h.BytesRecorded]
			micLevel.Store(int32(pcmPeak(chunk)))
			pcm = append(pcm, chunk...)
			h.BytesRecorded = 0
			atomic.StoreUint32(&h.Flags, atomic.LoadUint32(&h.Flags)&^WHDR_DONE)
			pWaveInAddBuffer.Call(r.hwi, uintptr(unsafe.Pointer(h)), hdrSize)
			next = (next + 1) % numBufs
		}
	}
}

func (r *recorder) release() {
	pWaveInReset.Call(r.hwi)
	for _, h := range r.hdrs {
		if h != nil {
			pWaveInUnprepareHeader.Call(r.hwi, uintptr(unsafe.Pointer(h)), hdrSize)
		}
	}
	pWaveInClose.Call(r.hwi)
	if r.mem != 0 {
		windows.VirtualFree(r.mem, 0, windows.MEM_RELEASE)
		r.mem = 0
	}
	windows.CloseHandle(r.ev)
}

// stop ends the recording and returns the raw PCM.
func (r *recorder) stop() []byte {
	close(r.stopCh)
	return <-r.doneCh
}

func pcmPeak(pcm []byte) int {
	peak := 0
	for i := 0; i+1 < len(pcm); i += 2 {
		v := int(int16(binary.LittleEndian.Uint16(pcm[i:])))
		if v < 0 {
			v = -v
		}
		if v > peak {
			peak = v
		}
	}
	return peak
}

func makeWAV(pcm []byte) []byte {
	out := make([]byte, 44+len(pcm))
	copy(out[0:], "RIFF")
	binary.LittleEndian.PutUint32(out[4:], uint32(36+len(pcm)))
	copy(out[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(out[16:], 16)
	binary.LittleEndian.PutUint16(out[20:], 1) // PCM
	binary.LittleEndian.PutUint16(out[22:], 1) // mono
	binary.LittleEndian.PutUint32(out[24:], sampleRate)
	binary.LittleEndian.PutUint32(out[28:], sampleRate*2)
	binary.LittleEndian.PutUint16(out[32:], 2)
	binary.LittleEndian.PutUint16(out[34:], 16)
	copy(out[36:], "data")
	binary.LittleEndian.PutUint32(out[40:], uint32(len(pcm)))
	copy(out[44:], pcm)
	return out
}
