//go:build windows

package main

// Meeting audio capture with WASAPI, called through COM vtables with plain
// syscalls (no cgo, no extra modules).
//
//   - loopback of the default playback device = what you hear (the others)
//   - the default microphone                    = your own voice
//
// Both are converted to 16 kHz mono 16-bit and mixed on a wall clock, so a
// stream that goes quiet (loopback sends nothing while nothing plays) or
// disappears never stalls the other. If the default device changes (headset
// plugged in) or is lost, the stream is reopened within a few seconds.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	ole32             = windows.NewLazySystemDLL("ole32.dll")
	pCoInitializeEx   = ole32.NewProc("CoInitializeEx")
	pCoUninitialize   = ole32.NewProc("CoUninitialize")
	pCoCreateInstance = ole32.NewProc("CoCreateInstance")
	pCoTaskMemFree    = ole32.NewProc("CoTaskMemFree")
)

var (
	clsidMMDeviceEnumerator = windows.GUID{Data1: 0xBCDE0395, Data2: 0xE52F, Data3: 0x467C, Data4: [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}}
	iidIMMDeviceEnumerator  = windows.GUID{Data1: 0xA95664D2, Data2: 0x9614, Data3: 0x4F35, Data4: [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}}
	iidIAudioClient         = windows.GUID{Data1: 0x1CB9AD4C, Data2: 0xDBFA, Data3: 0x4C32, Data4: [8]byte{0xB1, 0x78, 0xC2, 0xF5, 0x68, 0xA7, 0x03, 0xB2}}
	iidIAudioCaptureClient  = windows.GUID{Data1: 0xC8ADBD64, Data2: 0xE71E, Data3: 0x48A0, Data4: [8]byte{0xA4, 0xDE, 0x18, 0x5C, 0x39, 0x5C, 0xD3, 0x17}}
)

const (
	clsctxAll         = 0x17
	eRender           = 0
	eCapture          = 1
	eConsole          = 0
	streamLoopback    = 0x00020000 // AUDCLNT_STREAMFLAGS_LOOPBACK
	bufSilent         = 0x2        // AUDCLNT_BUFFERFLAGS_SILENT
	sBufferEmpty      = 0x08890001 // AUDCLNT_S_BUFFER_EMPTY
	coinitMulti       = 0x0
	waveFmtPCM        = 1
	waveFmtFloat      = 3
	waveFmtExtensible = 0xFFFE

	// vtable slots
	vRelease           = 2
	vGetDefaultEP      = 4 // IMMDeviceEnumerator
	vActivate          = 3 // IMMDevice
	vGetID             = 5
	vInitialize        = 3 // IAudioClient
	vGetMixFormat      = 8
	vStart             = 10
	vStop              = 11
	vGetService        = 14
	vGetBuffer         = 3 // IAudioCaptureClient
	vReleaseBuffer     = 4
	vGetNextPacketSize = 5
)

// vt returns the address of method idx of a COM object.
func vt(obj uintptr, idx int) uintptr {
	tbl := *(*uintptr)(ptrAt(obj))
	return *(*uintptr)(ptrAt(tbl + uintptr(idx)*unsafe.Sizeof(uintptr(0))))
}

func comRelease(obj uintptr) {
	if obj != 0 {
		syscall.SyscallN(vt(obj, vRelease), obj)
	}
}

func hrFailed(r uintptr) bool { return int32(uint32(r)) < 0 }

type hresult uint32

func (h hresult) Error() string { return fmt.Sprintf("HRESULT 0x%08X", uint32(h)) }

// ---- one capture stream ----

type wasStream struct {
	dev, client, capture uintptr
	id                   string
	channels, block, bps int
	kind                 int // 0 int16, 1 int24 packed, 2 int32, 3 float32
	rs                   resampler
	frame                []float64
}

func deviceID(dev uintptr) string {
	var p uintptr
	if r, _, _ := syscall.SyscallN(vt(dev, vGetID), dev, uintptr(unsafe.Pointer(&p))); hrFailed(r) || p == 0 {
		return ""
	}
	s := windows.UTF16PtrToString((*uint16)(ptrAt(p)))
	pCoTaskMemFree.Call(p)
	return s
}

func defaultDeviceID(enum uintptr, flow uint32) string {
	var dev uintptr
	if r, _, _ := syscall.SyscallN(vt(enum, vGetDefaultEP), enum, uintptr(flow), eConsole, uintptr(unsafe.Pointer(&dev))); hrFailed(r) {
		return ""
	}
	defer comRelease(dev)
	return deviceID(dev)
}

func openStream(enum uintptr, flow uint32) (s *wasStream, err error) {
	s = &wasStream{}
	defer func() {
		if err != nil {
			s.close()
			s = nil
		}
	}()
	r, _, _ := syscall.SyscallN(vt(enum, vGetDefaultEP), enum, uintptr(flow), eConsole, uintptr(unsafe.Pointer(&s.dev)))
	if hrFailed(r) {
		if uint32(r) == 0x80070490 {
			return nil, errors.New("no device found")
		}
		return nil, hresult(r)
	}
	s.id = deviceID(s.dev)
	r, _, _ = syscall.SyscallN(vt(s.dev, vActivate), s.dev, uintptr(unsafe.Pointer(&iidIAudioClient)), clsctxAll, 0, uintptr(unsafe.Pointer(&s.client)))
	if hrFailed(r) {
		return nil, fmt.Errorf("activate: %w", hresult(r))
	}
	var pwfx uintptr
	r, _, _ = syscall.SyscallN(vt(s.client, vGetMixFormat), s.client, uintptr(unsafe.Pointer(&pwfx)))
	if hrFailed(r) || pwfx == 0 {
		return nil, fmt.Errorf("mix format: %w", hresult(r))
	}
	defer pCoTaskMemFree.Call(pwfx)
	head := unsafe.Slice((*byte)(ptrAt(pwfx)), 18)
	tag := binary.LittleEndian.Uint16(head[0:])
	s.channels = int(binary.LittleEndian.Uint16(head[2:]))
	rate := int(binary.LittleEndian.Uint32(head[4:]))
	s.block = int(binary.LittleEndian.Uint16(head[12:]))
	bits := int(binary.LittleEndian.Uint16(head[14:]))
	if tag == waveFmtExtensible && binary.LittleEndian.Uint16(head[16:]) >= 22 {
		ext := unsafe.Slice((*byte)(ptrAt(pwfx)), 40)
		tag = uint16(binary.LittleEndian.Uint32(ext[24:])) // SubFormat.Data1: 1 = PCM, 3 = float
	}
	if s.channels < 1 || rate < 8000 || s.block < s.channels {
		return nil, fmt.Errorf("unsupported format (%d ch, %d Hz)", s.channels, rate)
	}
	s.bps = s.block / s.channels
	switch {
	case tag == waveFmtFloat && s.bps == 4:
		s.kind = 3
	case tag == waveFmtPCM && s.bps == 2:
		s.kind = 0
	case tag == waveFmtPCM && s.bps == 3:
		s.kind = 1
	case tag == waveFmtPCM && s.bps == 4:
		s.kind = 2
	default:
		return nil, fmt.Errorf("unsupported sample format (tag %d, %d bits)", tag, bits)
	}
	flags := uintptr(0)
	if flow == eRender {
		flags = streamLoopback
	}
	// 1 s shared buffer; we drain it every ~25 ms.
	r, _, _ = syscall.SyscallN(vt(s.client, vInitialize), s.client, 0, flags, 10_000_000, 0, pwfx, 0)
	if hrFailed(r) {
		return nil, fmt.Errorf("initialize: %w", hresult(r))
	}
	r, _, _ = syscall.SyscallN(vt(s.client, vGetService), s.client, uintptr(unsafe.Pointer(&iidIAudioCaptureClient)), uintptr(unsafe.Pointer(&s.capture)))
	if hrFailed(r) {
		return nil, fmt.Errorf("capture client: %w", hresult(r))
	}
	if r, _, _ = syscall.SyscallN(vt(s.client, vStart), s.client); hrFailed(r) {
		return nil, fmt.Errorf("start: %w", hresult(r))
	}
	s.rs.step = float64(rate) / sampleRate
	logf("meeting: opened %s stream, %d Hz, %d ch, kind %d", map[uint32]string{eRender: "loopback", eCapture: "mic"}[flow], rate, s.channels, s.kind)
	return s, nil
}

// read drains every waiting packet, appending 16 kHz mono samples to out.
func (s *wasStream) read(out *[]int16) error {
	for i := 0; i < 200; i++ {
		var n uint32
		if r, _, _ := syscall.SyscallN(vt(s.capture, vGetNextPacketSize), s.capture, uintptr(unsafe.Pointer(&n))); hrFailed(r) {
			return hresult(r)
		}
		if n == 0 {
			return nil
		}
		var data uintptr
		var frames, flags uint32
		r, _, _ := syscall.SyscallN(vt(s.capture, vGetBuffer), s.capture, uintptr(unsafe.Pointer(&data)),
			uintptr(unsafe.Pointer(&frames)), uintptr(unsafe.Pointer(&flags)), 0, 0)
		if uint32(r) == sBufferEmpty {
			return nil
		}
		if hrFailed(r) {
			return hresult(r)
		}
		if flags&bufSilent != 0 || data == 0 {
			for f := uint32(0); f < frames; f++ {
				s.rs.push(0, out)
			}
		} else {
			buf := unsafe.Slice((*byte)(ptrAt(data)), int(frames)*s.block)
			for f := 0; f < int(frames); f++ {
				s.rs.push(s.sample(buf[f*s.block:]), out)
			}
		}
		syscall.SyscallN(vt(s.capture, vReleaseBuffer), s.capture, uintptr(frames))
	}
	return nil
}

// sample averages all channels of one frame into -1..1.
func (s *wasStream) sample(b []byte) float64 {
	sum := 0.0
	for c := 0; c < s.channels; c++ {
		p := b[c*s.bps:]
		switch s.kind {
		case 0:
			sum += float64(int16(binary.LittleEndian.Uint16(p))) / 32768
		case 1:
			v := int32(uint32(p[0])<<8|uint32(p[1])<<16|uint32(p[2])<<24) >> 8
			sum += float64(v) / 8388608
		case 2:
			sum += float64(int32(binary.LittleEndian.Uint32(p))) / 2147483648
		case 3:
			sum += float64(math.Float32frombits(binary.LittleEndian.Uint32(p)))
		}
	}
	return sum / float64(s.channels)
}

func (s *wasStream) close() {
	if s == nil {
		return
	}
	if s.client != 0 {
		syscall.SyscallN(vt(s.client, vStop), s.client)
	}
	comRelease(s.capture)
	comRelease(s.client)
	comRelease(s.dev)
	s.capture, s.client, s.dev = 0, 0, 0
}

// resampler: a running box filter from the device rate down (or up) to 16 kHz.
// Plenty for speech recognition and almost free on the CPU.
type resampler struct {
	step, phase, sum float64
	cnt              int
}

func (r *resampler) push(x float64, out *[]int16) {
	r.sum += x
	r.cnt++
	r.phase++
	for r.phase >= r.step {
		v := x
		if r.cnt > 0 {
			v = r.sum / float64(r.cnt)
			r.sum, r.cnt = 0, 0
		}
		*out = append(*out, f2s(v))
		r.phase -= r.step
	}
}

func f2s(v float64) int16 {
	v *= 32767
	if v > 32767 {
		return 32767
	}
	if v < -32768 {
		return -32768
	}
	return int16(v)
}

// ---- mic + loopback mixer ----

type meetCapture struct {
	stopCh  chan struct{}
	doneCh  chan struct{}
	loopOK  atomic.Bool
	micOK   atomic.Bool
	loopErr string
	micErr  string
}

// startMeetCapture opens both streams on their own OS thread and calls sink
// with mixed 16 kHz mono samples about every 100 ms. muteMic reports when the
// microphone should be left out (while a dictation is recording).
func startMeetCapture(sink func([]int16), muteMic func() bool) (*meetCapture, error) {
	c := &meetCapture{stopCh: make(chan struct{}), doneCh: make(chan struct{})}
	ready := make(chan error, 1)
	go c.run(sink, muteMic, ready)
	if err := <-ready; err != nil {
		return nil, err
	}
	return c, nil
}

func (c *meetCapture) stop() {
	close(c.stopCh)
	<-c.doneCh
}

func (c *meetCapture) run(sink func([]int16), muteMic func() bool, ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(c.doneCh)
	defer func() {
		if r := recover(); r != nil {
			logf("meeting capture panic: %v", r)
		}
	}()

	if r, _, _ := pCoInitializeEx.Call(0, coinitMulti); hrFailed(r) && uint32(r) != 0x80010106 {
		ready <- fmt.Errorf("COM init failed (%v)", hresult(r))
		return
	}
	defer pCoUninitialize.Call()
	var enum uintptr
	r, _, _ := pCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)), uintptr(unsafe.Pointer(&enum)))
	if hrFailed(r) {
		ready <- fmt.Errorf("Windows audio isn't available (%v)", hresult(r))
		return
	}
	defer comRelease(enum)

	loop, lerr := openStream(enum, eRender)
	mic, merr := openStream(enum, eCapture)
	if lerr != nil {
		c.loopErr = lerr.Error()
		logf("meeting: loopback unavailable: %v", lerr)
	}
	if merr != nil {
		c.micErr = merr.Error()
		logf("meeting: mic unavailable: %v", merr)
	}
	if loop == nil && mic == nil {
		ready <- fmt.Errorf("couldn't open the microphone (%s) or the speakers (%s)", c.micErr, c.loopErr)
		return
	}
	c.loopOK.Store(loop != nil)
	c.micOK.Store(mic != nil)
	ready <- nil
	defer func() { loop.close(); mic.close() }()

	const lagMS = 300 // jitter buffer: devices deliver in bursts
	var micQ, loopQ []int16
	mixed := make([]int16, 0, sampleRate)
	t0 := time.Now()
	emitted := 0
	lastCheck := t0

	mix := func(final bool) {
		ms := time.Since(t0).Milliseconds()
		if !final {
			ms -= lagMS
		}
		n := int(ms)*sampleRate/1000 - emitted
		if n < sampleRate/10 && !(final && n > 0) {
			return
		}
		muted := muteMic()
		mixed = mixed[:0]
		for i := 0; i < n; i++ {
			v := 0
			if i < len(micQ) && !muted {
				v += int(micQ[i])
			}
			if i < len(loopQ) {
				v += int(loopQ[i])
			}
			if v > 32767 {
				v = 32767
			} else if v < -32768 {
				v = -32768
			}
			mixed = append(mixed, int16(v))
		}
		micQ = dropFront(micQ, n)
		loopQ = dropFront(loopQ, n)
		// A device clock running fast, or a stall, must not grow latency forever.
		micQ = capBacklog(micQ)
		loopQ = capBacklog(loopQ)
		emitted += n
		sink(mixed)
	}

	reopen := func(s **wasStream, flow uint32, ok *atomic.Bool) {
		cur := *s
		if cur != nil && defaultDeviceID(enum, flow) == cur.id {
			return
		}
		if cur != nil {
			cur.close()
			*s = nil
		}
		if ns, err := openStream(enum, flow); err == nil {
			*s = ns
			ok.Store(true)
		}
	}

	for {
		select {
		case <-c.stopCh:
			if mic != nil {
				_ = mic.read(&micQ)
			}
			if loop != nil {
				_ = loop.read(&loopQ)
			}
			mix(true)
			return
		default:
		}
		time.Sleep(25 * time.Millisecond)
		if mic != nil {
			if err := mic.read(&micQ); err != nil {
				logf("meeting: mic stream lost: %v", err)
				mic.close()
				mic = nil
			}
		}
		if loop != nil {
			if err := loop.read(&loopQ); err != nil {
				logf("meeting: loopback stream lost: %v", err)
				loop.close()
				loop = nil
			}
		}
		// Follow the default devices (headset plugged in, device lost).
		if time.Since(lastCheck) > 3*time.Second {
			lastCheck = time.Now()
			reopen(&mic, eCapture, &c.micOK)
			reopen(&loop, eRender, &c.loopOK)
		}
		mix(false)
	}
}

func dropFront(q []int16, n int) []int16 {
	if n >= len(q) {
		return q[:0]
	}
	m := copy(q, q[n:])
	return q[:m]
}

func capBacklog(q []int16) []int16 {
	if len(q) > sampleRate { // more than 1 s waiting: keep the newest 0.3 s
		return dropFront(q, len(q)-sampleRate*3/10)
	}
	return q
}
