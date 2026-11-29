package proxy

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"

	"github.com/your-username/ts-guardian/internal/docker"
	"tailscale.com/tsnet"
)

type Node struct {
	cfg     docker.ProxyConfig
	server  *tsnet.Server
	cancel  context.CancelFunc
	httpSrv *http.Server
	tcpLn   net.Listener
}

// StartNode khởi chạy 1 node tsnet độc lập cho 1 container
func StartNode(parentCtx context.Context, cfg docker.ProxyConfig, baseStateDir, authKey string) (*Node, error) {
	stateDir := filepath.Join(baseStateDir, cfg.Name)
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return nil, fmt.Errorf("tạo thư mục state thất bại: %w", err)
	}

	ctx, cancel := context.WithCancel(parentCtx)
	srv := &tsnet.Server{
		Hostname: cfg.Name,
		Dir:      stateDir,
		AuthKey:  authKey,
		Logf:     func(string, ...any) {}, // Giảm log rác của tsnet
	}

	node := &Node{
		cfg:    cfg,
		server: srv,
		cancel: cancel,
	}

	if cfg.Protocol == "tcp" {
		if err := node.startTCP(ctx); err != nil {
			cancel()
			_ = srv.Close()
			return nil, err
		}
	} else {
		if err := node.startHTTP(ctx); err != nil {
			cancel()
			_ = srv.Close()
			return nil, err
		}
	}

	log.Printf("[Proxy] Đã bật %s (%s) -> %s:%s", cfg.Name, cfg.Protocol, cfg.TargetIP, cfg.Port)
	return node, nil
}

func (n *Node) startHTTP(ctx context.Context) error {
	ln, err := n.server.ListenTLS("tcp", ":443")
	if err != nil {
		return fmt.Errorf("lắng nghe HTTPS thất bại: %w", err)
	}

	targetURL, err := url.Parse(fmt.Sprintf("%s://%s:%s", n.cfg.Scheme, n.cfg.TargetIP, n.cfg.Port))
	if err != nil {
		return err
	}

	rp := httputil.NewSingleHostReverseProxy(targetURL)
	rp.Transport = &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}

	lc, _ := n.server.LocalClient()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Tích hợp Tailscale WhoIs SSO
		if n.cfg.WhoIsAuth && lc != nil {
			if who, err := lc.WhoIs(r.Context(), r.RemoteAddr); err == nil && who.UserProfile != nil {
				r.Header.Set("Remote-User", who.UserProfile.LoginName)
				r.Header.Set("Remote-Email", who.UserProfile.LoginName)
				r.Header.Set("Remote-Name", who.UserProfile.DisplayName)
			}
		}
		rp.ServeHTTP(w, r)
	})

	n.httpSrv = &http.Server{Handler: handler}
	go func() {
		if err := n.httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("[Proxy:%s] Lỗi HTTP server: %v", n.cfg.Name, err)
		}
	}()
	return nil
}

func (n *Node) startTCP(ctx context.Context) error {
	ln, err := n.server.Listen("tcp", ":"+n.cfg.Port)
	if err != nil {
		return fmt.Errorf("lắng nghe TCP :%s thất bại: %w", n.cfg.Port, err)
	}
	n.tcpLn = ln
	targetAddr := net.JoinHostPort(n.cfg.TargetIP, n.cfg.Port)

	go func() {
		for {
			clientConn, err := ln.Accept()
			if err != nil {
				select {
				case <-ctx.Done():
					return
				default:
					continue
				}
			}
			go pipeTCP(clientConn, targetAddr)
		}
	}()
	return nil
}

func pipeTCP(src net.Conn, targetAddr string) {
	defer src.Close()
	dst, err := net.Dial("tcp", targetAddr)
	if err != nil {
		return
	}
	defer dst.Close()

	go func() { _, _ = io.Copy(dst, src) }()
	_, _ = io.Copy(src, dst)
}

func (n *Node) Stop() {
	n.cancel()
	if n.httpSrv != nil {
		_ = n.httpSrv.Close()
	}
	if n.tcpLn != nil {
		_ = n.tcpLn.Close()
	}
	_ = n.server.Close()
	log.Printf("[Proxy] Đã dừng %s", n.cfg.Name)
}
