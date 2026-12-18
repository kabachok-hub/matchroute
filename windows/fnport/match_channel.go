package main

import (
	"net"
	"time"
)

// The socket tells us only how MatchRoute sent packets. In particular a
// direct socket can still be carried by a system-wide tunnel outside the app.
type channelSample struct {
	flow           *uflow
	socket         *net.UDPConn
	kind, live     string
	at, entry      time.Time
	sent, received int64
	failures       int64
}

func (s *channelSample) advance(next channelSample, sent, received int64, reply time.Time) {
	next.sent, next.received = sent, received
	if next.flow != nil && next.flow == s.flow && next.socket == s.socket && next.kind == s.kind && next.entry.Equal(s.entry) &&
		next.at.After(s.at) && next.at.Sub(s.at) <= 5*time.Second && next.failures == s.failures && sent > s.sent && received > s.received &&
		reply.After(s.at) && !reply.After(next.at) && next.at.Sub(reply) < 4*time.Second {
		next.live = next.kind
	}
	*s = next
}
func liveChannel(now time.Time, m matchEvent, h matchHealth) string {
	if !desktopHasLiveMatchReply(now, m, h) || now.Sub(h.lastReply) >= 4*time.Second {
		return ""
	}
	switch h.channel {
	case directPath:
		return "прямой сокет"
	case warpPath, relayPath, "ВПН":
		return h.channel
	}
	return ""
}
