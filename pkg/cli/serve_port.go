package cli

import (
	"fmt"
	"net"
	"strconv"
	"strings"
)

func (o ServeOptions) validate() error {
	if strings.TrimSpace(o.Host) == "" {
		return fmt.Errorf("host cannot be empty")
	}
	if o.Port < 1 || o.Port > 65535 {
		return fmt.Errorf("invalid --port %d", o.Port)
	}
	if o.Dev && (o.UIPort < 0 || o.UIPort > 65535) {
		return fmt.Errorf("invalid --ui-port %d", o.UIPort)
	}
	return ValidatePromptDirs(o.PromptDirs)
}

func listenCaptainServer(host string, port int) (net.Listener, string, int, error) {
	listener, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, "", 0, fmt.Errorf("listen on %s:%d: %w", host, port, err)
	}
	tcpAddr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		_ = listener.Close()
		return nil, "", 0, fmt.Errorf("unexpected listener address %T", listener.Addr())
	}
	return listener, net.JoinHostPort(host, strconv.Itoa(tcpAddr.Port)), tcpAddr.Port, nil
}
