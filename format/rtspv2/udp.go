package rtspv2

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// Transport selection for RTSPClientOptions.Transport.
const (
	TransportTCP  = "tcp"  // RTP interleaved over the RTSP TCP connection (default)
	TransportUDP  = "udp"  // RTP/RTCP over UDP unicast
	TransportAuto = "auto" // try UDP first, fall back to TCP
)

const (
	udpProbeTimeout = 3 * time.Second
	rtcpInterval    = 5 * time.Second
)

type udpTrack struct {
	channel   int // synthetic interleaved channel id used by the demuxer (RTP)
	rtp, rtcp *net.UDPConn
	srvRTP    *net.UDPAddr
	srvRTCP   *net.UDPAddr
	ssrc      uint32
	srcIPs    []net.IP
}

// listenUDPPair opens an RTP/RTCP socket pair on an even/odd port pair.
func listenUDPPair() (rtp, rtcp *net.UDPConn, err error) {
	for i := 0; i < 20; i++ {
		rtp, err = net.ListenUDP("udp", &net.UDPAddr{})
		if err != nil {
			return nil, nil, err
		}
		port := rtp.LocalAddr().(*net.UDPAddr).Port
		if port%2 == 0 {
			rtcp, err = net.ListenUDP("udp", &net.UDPAddr{Port: port + 1})
			if err == nil {
				_ = rtp.SetReadBuffer(1 << 20)
				return rtp, rtcp, nil
			}
		}
		rtp.Close()
	}
	return nil, nil, errors.New("RTSP Client: could not allocate UDP port pair")
}

// parseTransportPorts reads server_port=a-b and source=x from a Transport header.
func parseTransportPorts(val string) (rtp, rtcp int, source string) {
	for _, part := range strings.Split(val, ";") {
		part = strings.TrimSpace(part)
		switch {
		case strings.HasPrefix(part, "server_port="):
			p := strings.SplitN(strings.TrimPrefix(part, "server_port="), "-", 2)
			rtp, _ = strconv.Atoi(p[0])
			if len(p) == 2 {
				rtcp, _ = strconv.Atoi(p[1])
			} else {
				rtcp = rtp + 1
			}
		case strings.HasPrefix(part, "source="):
			source = strings.TrimPrefix(part, "source=")
		}
	}
	return
}

// addUDPTrack registers sockets for a track after a successful SETUP.
func (client *RTSPClient) addUDPTrack(channel int, rtp, rtcp *net.UDPConn) error {
	if client.srvRTPPort == 0 {
		return errors.New("RTSP Client: camera did not return server_port for UDP transport")
	}
	host, _, _ := net.SplitHostPort(client.conn.RemoteAddr().String())
	ips := []net.IP{net.ParseIP(host)}
	if client.srvSource != "" {
		if ip := net.ParseIP(client.srvSource); ip != nil {
			ips = append(ips, ip)
		}
	}
	srvIP := ips[len(ips)-1]
	if srvIP == nil {
		return errors.New("RTSP Client: cannot determine server address")
	}
	t := &udpTrack{
		channel: channel,
		rtp:     rtp,
		rtcp:    rtcp,
		srvRTP:  &net.UDPAddr{IP: srvIP, Port: client.srvRTPPort},
		srvRTCP: &net.UDPAddr{IP: srvIP, Port: client.srvRTCPPort},
		srcIPs:  ips,
	}
	var b [4]byte
	_, _ = rand.Read(b[:])
	t.ssrc = binary.BigEndian.Uint32(b[:])
	client.udpTracks = append(client.udpTracks, t)
	// open NAT/firewall pinholes and let the camera learn our ports
	_, _ = rtp.WriteToUDP(rtcpReceiverReport(t.ssrc), t.srvRTP)
	_, _ = rtcp.WriteToUDP(rtcpReceiverReport(t.ssrc), t.srvRTCP)
	return nil
}

// rtcpReceiverReport builds an empty RTCP receiver report.
func rtcpReceiverReport(ssrc uint32) []byte {
	b := make([]byte, 8)
	b[0] = 0x80
	b[1] = RTCPReceiverReport
	binary.BigEndian.PutUint16(b[2:], 1)
	binary.BigEndian.PutUint32(b[4:], ssrc)
	return b
}

func (t *udpTrack) allowed(ip net.IP) bool {
	for _, a := range t.srcIPs {
		if a != nil && a.Equal(ip) {
			return true
		}
	}
	return false
}

// startUDPReaders starts a reader per socket. RTP datagrams are wrapped in a
// synthetic interleaved frame ('$', channel, length) so that the TCP demuxer
// path can be reused unchanged, and are delivered on client.udpFrames.
func (client *RTSPClient) startUDPReaders() {
	client.udpFrames = make(chan *[]byte, 3000)
	client.udpDone = make(chan struct{})
	for _, t := range client.udpTracks {
		go func(t *udpTrack) {
			buf := make([]byte, 65536)
			for {
				n, from, err := t.rtp.ReadFromUDP(buf)
				if err != nil {
					return
				}
				if n < RTPHeaderSize || !t.allowed(from.IP) {
					continue
				}
				frame := make([]byte, n+4)
				frame[0] = 0x24
				frame[1] = byte(t.channel)
				binary.BigEndian.PutUint16(frame[2:], uint16(n))
				copy(frame[4:], buf[:n])
				select {
				case client.udpFrames <- &frame:
				case <-client.udpDone:
					return
				}
			}
		}(t)
		go func(t *udpTrack) {
			buf := make([]byte, 2048)
			for {
				if _, _, err := t.rtcp.ReadFromUDP(buf); err != nil {
					return
				}
			}
		}(t)
	}
	go func() {
		tick := time.NewTicker(rtcpInterval)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				for _, t := range client.udpTracks {
					_, _ = t.rtcp.WriteToUDP(rtcpReceiverReport(t.ssrc), t.srvRTCP)
				}
			case <-client.udpDone:
				return
			}
		}
	}()
}

func (client *RTSPClient) closeUDP() {
	client.udpOnce.Do(func() {
		if client.udpDone != nil {
			close(client.udpDone)
		}
		for _, t := range client.udpTracks {
			t.rtp.Close()
			t.rtcp.Close()
		}
	})
}

// waitFirstUDP blocks until the first RTP datagram arrives (used to probe
// whether UDP works through the network in auto mode).
func (client *RTSPClient) waitFirstUDP() error {
	select {
	case f := <-client.udpFrames:
		client.udpFirst = f
		return nil
	case <-time.After(udpProbeTimeout):
		return fmt.Errorf("no UDP RTP packets received within %s", udpProbeTimeout)
	}
}

func (client *RTSPClient) startStreamUDP() {
	defer func() {
		client.Signals <- SignalStreamRTPStop
	}()
	keepAlive := 25 * time.Second
	if client.sessionTimeout > 0 {
		if k := time.Duration(client.sessionTimeout) * time.Second / 2; k < keepAlive {
			keepAlive = k
		}
	}
	kaTicker := time.NewTicker(keepAlive)
	defer kaTicker.Stop()
	idle := time.NewTimer(client.options.ReadWriteTimeout)
	defer idle.Stop()

	process := func(f *[]byte) bool {
		if err := client.handleInterleavedRTP(f); err != nil {
			client.Println(err)
			return false
		}
		return true
	}
	if client.udpFirst != nil {
		if !process(client.udpFirst) {
			return
		}
		client.udpFirst = nil
	}
	for {
		select {
		case f := <-client.udpFrames:
			if !idle.Stop() {
				select {
				case <-idle.C:
				default:
				}
			}
			idle.Reset(client.options.ReadWriteTimeout)
			if !process(f) {
				return
			}
		case <-idle.C:
			client.Println("RTSP Client UDP: no RTP data received, timing out")
			return
		case <-kaTicker.C:
			client.reqMu.Lock()
			err := client.request(OPTIONS, nil, client.control, false, false)
			client.reqMu.Unlock()
			if err != nil {
				client.Println("RTSP Client UDP keep-alive", err)
				return
			}
		case <-client.udpDone:
			return
		}
	}
}
