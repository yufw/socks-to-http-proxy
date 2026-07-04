package main

import (
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/proxy"
)

const (
	defaultListenAddr = ":8080"
	defaultSocksAddr  = "localhost:1080"
)

var hopByHopHeaders = []string{
	"Connection",
	"Keep-Alive",
	"Proxy-Authenticate",
	"Proxy-Authorization",
	"Proxy-Connection",
	"TE",
	"Trailer",
	"Transfer-Encoding",
	"Upgrade",
}

func proxyHTTP(w http.ResponseWriter, req *http.Request, client *http.Client) {
	outReq := req.Clone(req.Context())
	outReq.RequestURI = ""
	removeHopByHopHeaders(outReq.Header)

	resp, err := client.Do(outReq)
	if err != nil {
		log.Print(err)
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	log.Println(resp.StatusCode)
	log.Println(resp.Header)

	removeHopByHopHeaders(resp.Header)
	copyHeader(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	n, err := io.Copy(w, resp.Body)
	if err != nil {
		log.Printf("io.Copy: %v", err)
	}
	log.Printf("copied %d bytes", n)
}

func proxyHTTPS(w http.ResponseWriter, req *http.Request, dialer proxy.Dialer) {
	log.Printf("CONNECT requested to %v (from %v)", req.Host, req.RemoteAddr)

	hj, ok := w.(http.Hijacker)
	if !ok {
		log.Print("http server doesn't support hijacking connection")
		http.Error(w, "connection hijacking unsupported", http.StatusInternalServerError)
		return
	}

	targetConn, err := dialer.Dial("tcp", req.Host)
	if err != nil {
		log.Println("failed to dial to target", req.Host)
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}

	clientConn, rw, err := hj.Hijack()
	if err != nil {
		targetConn.Close()
		log.Print("http hijacking failed: ", err)
		return
	}

	if _, err := clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		targetConn.Close()
		clientConn.Close()
		log.Print("failed to write CONNECT response: ", err)
		return
	}

	clientReader := io.Reader(clientConn)
	if buffered := rw.Reader.Buffered(); buffered > 0 {
		clientReader = io.MultiReader(io.LimitReader(rw.Reader, int64(buffered)), clientConn)
	}

	log.Println("tunnel established")
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		tunnelConn(targetConn, clientReader)
	}()
	go func() {
		defer wg.Done()
		tunnelConn(clientConn, targetConn)
	}()
	go func() {
		wg.Wait()
		targetConn.Close()
		clientConn.Close()
	}()
}

func tunnelConn(dst net.Conn, reader io.Reader) {
	if _, err := io.Copy(dst, reader); err != nil {
		log.Printf("tunnel copy: %v", err)
	}
	closeWrite(dst)
}

func closeWrite(conn net.Conn) {
	if c, ok := conn.(interface{ CloseWrite() error }); ok {
		if err := c.CloseWrite(); err != nil {
			log.Printf("close write: %v", err)
		}
		return
	}
	conn.Close()
}

func copyHeader(dst, src http.Header) {
	for k, vv := range src {
		for _, v := range vv {
			dst.Add(k, v)
		}
	}
}

func removeHopByHopHeaders(header http.Header) {
	for _, h := range header.Values("Connection") {
		for _, field := range strings.Split(h, ",") {
			header.Del(strings.TrimSpace(field))
		}
	}

	for _, h := range hopByHopHeaders {
		header.Del(h)
	}
}

func envOrDefault(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func main() {
	var (
		listenAddr  = flag.String("listen", envOrDefault("LISTEN_ADDR", defaultListenAddr), "HTTP proxy listen address")
		socksAddr   = flag.String("socks", envOrDefault("SOCKS_ADDR", defaultSocksAddr), "upstream SOCKS5 address")
		dialTimeout = flag.Duration("dial-timeout",
			10*time.Second,
			"upstream dial timeout",
		)
		readHeaderTimeout = flag.Duration("read-header-timeout",
			10*time.Second,
			"server read header timeout",
		)
		idleTimeout = flag.Duration("idle-timeout",
			120*time.Second,
			"server idle timeout",
		)
	)
	flag.Parse()

	forwardDialer := &net.Dialer{
		Timeout:   *dialTimeout,
		KeepAlive: 30 * time.Second,
	}

	dialer, err := proxy.SOCKS5("tcp", *socksAddr, nil, forwardDialer)
	if err != nil {
		log.Fatal(err)
	}

	transport := &http.Transport{
		Dial:              dialer.Dial,
		Proxy:             nil,
		DisableKeepAlives: false,
	}

	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	server := http.Server{
		Addr:              *listenAddr,
		ReadHeaderTimeout: *readHeaderTimeout,
		IdleTimeout:       *idleTimeout,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			log.Println("Host:", req.Host)
			log.Println("Header:", req.Header)
			log.Println("Method:", req.Method)

			if req.Method == http.MethodConnect {
				proxyHTTPS(w, req, dialer)
			} else {
				proxyHTTP(w, req, client)
			}

		}),
	}

	log.Printf("listening on %s, forwarding through SOCKS5 %s", *listenAddr, *socksAddr)
	log.Fatal(server.ListenAndServe())
}
