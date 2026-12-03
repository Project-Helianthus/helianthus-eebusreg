package outputpeer

import "sync"

// FrameCapture records outbound frames from an offline peer fixture.
type FrameCapture struct {
	mu     sync.Mutex
	frames [][]byte
}

// WriteShipMessageWithPayload records a copy of the outbound payload.
func (c *FrameCapture) WriteShipMessageWithPayload(payload []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.frames = append(c.frames, append([]byte(nil), payload...))
}

// Drain returns the captured frames and resets the capture.
func (c *FrameCapture) Drain() [][]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	frames := c.frames
	c.frames = nil
	return frames
}
