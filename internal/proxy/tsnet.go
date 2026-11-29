package proxy

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/boystyle2010/ts-guardian/internal/docker"
	"tailscale.com/tsnet"
)

type Node struct {
	cfg        docker.ProxyConfig
	controlURL string
	server     *tsnet.Server
	cancel     context.CancelFunc
	httpSrv    *http.Server
	tcpLn      net.Listener

	ipMu       sync.RWMutex
	targetIP   string
	wakeMu     sync.Mutex
	awake      atomic.Bool
	lastActive atomic.Int64
}

// StartNode khởi chạy 1 node tsnet độc lập cho 1 container
func StartNode(parentCtx context.Context, cfg docker.ProxyConfig, baseStateDir, authKey, controlURL string) (*Node, error) {
	stateDir := filepath.Join(baseStateDir, cfg.Name)
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return nil, fmt.Errorf("tạo thư mục state thất bại: %w", err)
	}

	ctx, cancel := context.WithCancel(parentCtx)
	srv := &tsnet.Server{
		Hostname: cfg.Name,
		Dir:      stateDir,
		AuthKey:  authKey,
		Logf:     func(string, ...any) {},
	}

	node := &Node{
		cfg:        cfg,
		controlURL: controlURL,
		server:     srv,
		cancel:     cancel,
		targetIP:   cfg.TargetIP,
	}
	node.awake.Store(cfg.TargetIP != "")
	node.touch()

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

	if cfg.SleepTimeout > 0 {
		go node.idleLoop(ctx)
	}

	log.Printf("[Worker:%s] Sẵn sàng (%s, sleep=%v)", cfg.Name, cfg.Protocol, cfg.SleepTimeout)
	return node, nil
}

func (n *Node) touch() {
	n.lastActive.Store(time.Now().UnixNano())
}

func (n *Node) getTargetIP() string {
	n.ipMu.RLock()
	defer n.ipMu.RUnlock()
	return n.targetIP
}

func (n *Node) setTargetIP(ip string) {
	n.ipMu.Lock()
	n.targetIP = ip
	n.ipMu.Unlock()
}

// ensureAwake tự đánh thức container nếu đang ngủ và chờ cổng đích sẵn sàng
func (n *Node) ensureAwake(ctx context.Context) error {
	if n.awake.Load() && n.getTargetIP() != "" {
		return nil
	}

	n.wakeMu.Lock()
	defer n.wakeMu.Unlock()

	if n.awake.Load() && n.getTargetIP() != "" {
		return nil
	}
	if n.controlURL == "" {
		return fmt.Errorf("chưa cấu hình CONTROL_URL để đánh thức container")
	}

	log.Printf("[Worker:%s] Đang đánh thức container...", n.cfg.Name)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/internal/wake?id=%s", n.controlURL, n.cfg.ContainerID), nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("supervisor trả về lỗi %d khi đánh thức", resp.StatusCode)
	}

	var result struct {
		IP string `json:"ip"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil || result.IP == "" {
		return fmt.Errorf("không nhận được IP sau khi đánh thức")
	}
	n.setTargetIP(result.IP)

	// Chờ tối đa 15 giây cho ứng dụng bên trong mở cổng
	targetAddr := net.JoinHostPort(result.IP, n.cfg.Port)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", targetAddr, 500*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}

	n.awake.Store(true)
	n.touch()
	log.Printf("[Worker:%s] Container đã thức dậy tại %s", n.cfg.Name, targetAddr)
	return nil
}

func (n *Node) idleLoop(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !n.awake.Load() {
				continue
			}
			last := time.Unix(0, n.lastActive.Load())
			if time.Since(last) < n.cfg.SleepTimeout {
				continue
			}

			n.wakeMu.Lock()
			if n.awake.Load() && time.Since(time.Unix(0, n.lastActive.Load())) >= n.cfg.SleepTimeout && n.controlURL != "" {
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/internal/sleep?id=%s", n.controlURL, n.cfg.ContainerID), nil)
				if err == nil {
					if resp, err := http.DefaultClient.Do(req); err == nil {
						_ = resp.Body.Close()
						if resp.StatusCode == http.StatusOK {
							n.awake.Store(false)
							log.Printf("[Worker:%s] Không có truy cập quá %v -> đã chuyển sang ngủ đông", n.cfg.Name, n.cfg.SleepTimeout)
						}
					}
				}
			}
			n.wakeMu.Unlock()
		}
	}
}

func (n *Node) startHTTP(ctx context.Context) error {
	ln, err := n.server.ListenTLS("tcp", ":443")
	if err != nil {
		return fmt.Errorf("lắng nghe HTTPS thất bại: %w", err)
	}

	rp := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = n.cfg.Scheme
			req.URL.Host = net.JoinHostPort(n.getTargetIP(), n.cfg.Port)
		},
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}

	lc, _ := n.server.LocalClient()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.touch()
		if err := n.ensureAwake(r.Context()); err != nil {
			http.Error(w, "Không thể đánh thức container: "+err.Error(), http.StatusBadGateway)
			return
		}
		if n.cfg.WhoIsAuth && lc != nil {
			if who, err := lc.WhoIs(r.Context(), r.RemoteAddr); err == nil && who.UserProfile != nil {
				r.Header.Set("Remote-User", who.UserProfile.LoginName)
				r.Header.Set("Remote-Email", who.UserProfile.LoginName)
				r.Header.Set("Remote-Name", who.UserProfile.DisplayName)
			}
		}
		rp.ServeHTTP(w, r)
		n.touch()
	})

	n.httpSrv = &http.Server{Handler: handler}
	go func() {
		if err := n.httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("[Worker:%s] Lỗi HTTP server: %v", n.cfg.Name, err)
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
			go func(c net.Conn) {
				n.touch()
				if err := n.ensureAwake(ctx); err != nil {
					_ = c.Close()
					return
				}
				pipeTCP(c, net.JoinHostPort(n.getTargetIP(), n.cfg.Port))
				n.touch()
			}(clientConn)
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
	log.Printf("[Worker:%s] Đã dừng", n.cfg.Name)
}
