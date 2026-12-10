package notifymail

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

func TestRelayReplyBoundary(t *testing.T) {
	for _, tc := range []struct {
		reply    string
		expected Result
	}{{"250 accepted", Sent}, {"451 try again", Retry}, {"550 refused", Rejected}, {"", Uncertain}} {
		t.Run(fmt.Sprint(tc.expected), func(t *testing.T) {
			listener, e := net.Listen("tcp", "127.0.0.1:0")
			if e != nil {
				t.Fatal(e)
			}
			defer listener.Close()
			done := make(chan bool, 1)
			go func() {
				c, e := listener.Accept()
				if e != nil {
					done <- false
					return
				}
				defer c.Close()
				c.SetDeadline(time.Now().Add(5 * time.Second))
				fmt.Fprint(c, "220 test ESMTP\r\n")
				scan := bufio.NewScanner(c)
				data := false
				messageID := false
				for scan.Scan() {
					s := scan.Text()
					if data {
						if s == "Message-ID: <test@veyops.local>" {
							messageID = true
						}
						if s == "." {
							if tc.reply != "" {
								fmt.Fprint(c, tc.reply+"\r\n")
							}
							done <- messageID
							return
						}
						continue
					}
					if s == "DATA" {
						fmt.Fprint(c, "354 send message\r\n")
						data = true
					} else {
						fmt.Fprint(c, "250 ok\r\n")
					}
				}
				done <- false
			}()
			config := Config{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, FromEmail: "ops@example.test", Security: "NONE"}
			if got := Send(t.Context(), config, "", "", "oncall@example.test", "test", "测试告警", "详情"); got != tc.expected {
				t.Errorf("receipt=%v, want %v", got, tc.expected)
			}
			if !<-done {
				t.Fatal("missing stable message ID")
			}
			if got := Send(t.Context(), config, "user", "password", "oncall@example.test", "test", "test", strings.Repeat("x", 2)); got != Rejected {
				t.Fatal("plaintext SMTP auth allowed")
			}
		})
	}
}
