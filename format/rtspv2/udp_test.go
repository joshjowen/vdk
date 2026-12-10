package rtspv2

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testSDP = "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=t\r\nt=0 0\r\n" +
	"m=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\n" +
	"a=fmtp:96 packetization-mode=1;sprop-parameter-sets=Z0IAKeKQFAe2AtwEBAaQeJEV,aM48gA==\r\na=control:track1\r\n"

// fakeServer is a minimal RTSP server. If rejectUDP is set it answers 461 to UDP SETUP;
// if blackhole is set it accepts UDP SETUP but never sends RTP.
// teardowns receives the Session header of each TEARDOWN seen by a fake server.
var teardowns = make(chan string, 16)

func fakeServer(t *testing.T, rejectUDP, blackhole bool) (addr string, tcpSetups, udpSetups *int) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	tcpSetups, udpSetups = new(int), new(int)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(c, rejectUDP, blackhole, tcpSetups, udpSetups)
		}
	}()
	return ln.Addr().String(), tcpSetups, udpSetups
}

func rtpPacket(seq uint16, ts uint32, nal []byte) []byte {
	p := make([]byte, 12, 12+len(nal))
	p[0] = 0x80
	p[1] = 0x80 | 96
	binary.BigEndian.PutUint16(p[2:], seq)
	binary.BigEndian.PutUint32(p[4:], ts)
	return append(p, nal...)
}

func serve(c net.Conn, rejectUDP, blackhole bool, tcpSetups, udpSetups *int) {
	defer c.Close()
	r := bufio.NewReader(c)
	var clientPort int
	var udpSock *net.UDPConn
	interleaved := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		method := fields[0]
		hdr := map[string]string{}
		for {
			l, err := r.ReadString('\n')
			if err != nil {
				return
			}
			l = strings.TrimSpace(l)
			if l == "" {
				break
			}
			kv := strings.SplitN(l, ":", 2)
			hdr[kv[0]] = strings.TrimSpace(kv[1])
		}
		cseq := hdr["CSeq"]
		switch method {
		case "OPTIONS":
			fmt.Fprintf(c, "RTSP/1.0 200 OK\r\nCSeq: %s\r\nPublic: OPTIONS, DESCRIBE, SETUP, PLAY\r\n\r\n", cseq)
		case "DESCRIBE":
			fmt.Fprintf(c, "RTSP/1.0 200 OK\r\nCSeq: %s\r\nContent-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s", cseq, len(testSDP), testSDP)
		case "SETUP":
			tr := hdr["Transport"]
			if strings.Contains(tr, "/TCP") {
				*tcpSetups++
				interleaved = true
				fmt.Fprintf(c, "RTSP/1.0 200 OK\r\nCSeq: %s\r\nSession: 1234;timeout=60\r\nTransport: %s\r\n\r\n", cseq, tr)
				continue
			}
			*udpSetups++
			if rejectUDP {
				fmt.Fprintf(c, "RTSP/1.0 461 Unsupported Transport\r\nCSeq: %s\r\n\r\n", cseq)
				continue
			}
			i := strings.Index(tr, "client_port=")
			clientPort, _ = strconv.Atoi(strings.SplitN(tr[i+len("client_port="):], "-", 2)[0])
			udpSock, _ = net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1")})
			sp := udpSock.LocalAddr().(*net.UDPAddr).Port
			fmt.Fprintf(c, "RTSP/1.0 200 OK\r\nCSeq: %s\r\nSession: 1234;timeout=60\r\nTransport: RTP/AVP;unicast;client_port=%d-%d;server_port=%d-%d\r\n\r\n", cseq, clientPort, clientPort+1, sp, sp+1)
		case "PLAY":
			fmt.Fprintf(c, "RTSP/1.0 200 OK\r\nCSeq: %s\r\nSession: 1234\r\n\r\n", cseq)
			idr := append([]byte{0x65}, make([]byte, 50)...)
			if interleaved {
				go func() {
					for i := 0; i < 50; i++ {
						p := rtpPacket(uint16(i), uint32(i*3000), idr)
						f := append([]byte{0x24, 0, byte(len(p) >> 8), byte(len(p))}, p...)
						c.Write(f)
						time.Sleep(10 * time.Millisecond)
					}
				}()
			} else if udpSock != nil && !blackhole {
				go func() {
					dst := &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: clientPort}
					for i := 0; i < 50; i++ {
						udpSock.WriteToUDP(rtpPacket(uint16(i), uint32(i*3000), idr), dst)
						time.Sleep(10 * time.Millisecond)
					}
				}()
			}
		case "TEARDOWN":
			select {
			case teardowns <- hdr["Session"]:
			default:
			}
			return
		}
	}
}

func recvPacket(t *testing.T, c *RTSPClient) {
	select {
	case p := <-c.OutgoingPacketQueue:
		if len(p.Data) == 0 {
			t.Fatal("empty packet")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no packet demuxed")
	}
}

func opts(addr, transport string) RTSPClientOptions {
	return RTSPClientOptions{URL: "rtsp://" + addr + "/x", DialTimeout: time.Second, ReadWriteTimeout: 2 * time.Second, DisableAudio: true, Transport: transport}
}

func TestUDPTransport(t *testing.T) {
	addr, tcp, udp := fakeServer(t, false, false)
	c, err := Dial(opts(addr, "udp"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	recvPacket(t, c)
	if *udp != 1 || *tcp != 0 {
		t.Fatalf("udp=%d tcp=%d", *udp, *tcp)
	}
}

func TestTCPDefault(t *testing.T) {
	addr, tcp, udp := fakeServer(t, false, false)
	c, err := Dial(opts(addr, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	recvPacket(t, c)
	if *tcp != 1 || *udp != 0 {
		t.Fatalf("udp=%d tcp=%d", *udp, *tcp)
	}
}

func TestAutoFallbackOnReject(t *testing.T) {
	addr, tcp, udp := fakeServer(t, true, false)
	c, err := Dial(opts(addr, "auto"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	recvPacket(t, c)
	if *udp != 1 || *tcp != 1 {
		t.Fatalf("udp=%d tcp=%d", *udp, *tcp)
	}
}

func TestAutoFallbackOnNoData(t *testing.T) {
	addr, tcp, udp := fakeServer(t, false, true)
	for len(teardowns) > 0 { // drop those left over from earlier tests
		<-teardowns
	}
	c, err := Dial(opts(addr, "auto"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// the abandoned UDP session must be torn down (the TCP one is still open)
	select {
	case session := <-teardowns:
		if session != "1234" {
			t.Fatalf("TEARDOWN session %q", session)
		}
	case <-time.After(time.Second):
		t.Fatal("no TEARDOWN for abandoned UDP session")
	}
	recvPacket(t, c)
	if *udp != 1 || *tcp != 1 {
		t.Fatalf("udp=%d tcp=%d", *udp, *tcp)
	}
}
