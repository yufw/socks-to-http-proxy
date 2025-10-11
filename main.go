package main

import (
	"io"
	"log"
	"net/http"

	"golang.org/x/net/proxy"
)

var socksAddr = "192.168.5.154:1080"

func proxyHTTP(w http.ResponseWriter, req *http.Request, client *http.Client) {
	req.RequestURI = ""
	resp, err := client.Do(req)
	if err != nil {
		http.Error(w, err.Error(), resp.StatusCode)
		log.Fatal("ServeHTTP:", err)
	}
	log.Println(resp.StatusCode)
	log.Println(resp.Header)
	defer resp.Body.Close()

	copyHeader(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	n, err := io.Copy(w, resp.Body)
	if err != nil {
		log.Fatal("io.Copy:", err)
	}
	log.Printf("copied %d bytes", n)
}

func proxyHTTPS(w http.ResponseWriter, req *http.Request, dialer proxy.Dialer) {
	log.Printf("CONNECT requested to %v (from %v)", req.Host, req.RemoteAddr)

	targetConn, err := dialer.Dial("tcp", req.Host)
	if err != nil {
		log.Println("failed to dial to target", req.Host)
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}

	w.WriteHeader(http.StatusOK)
	hj, ok := w.(http.Hijacker)
	if !ok {
		log.Fatal("http server doesn't support hijacking connection")
	}

	clientConn, _, err := hj.Hijack()
	if err != nil {
		log.Fatal("http hijacking failed")
	}

	log.Println("tunnel established")
	go tunnelConn(targetConn, clientConn)
	go tunnelConn(clientConn, targetConn)
}

func tunnelConn(dst io.WriteCloser, src io.ReadCloser) {
	io.Copy(dst, src)
	dst.Close()
	src.Close()
}

func copyHeader(dst, src http.Header) {
	for k, vv := range src {
		for _, v := range vv {
			dst.Add(k, v)
		}
	}
}

func main() {
	dialer, err := proxy.SOCKS5("tcp", socksAddr, nil, proxy.Direct)
	if err != nil {
		log.Fatal(err)
	}

	transport := &http.Transport{
		Dial: dialer.Dial,
	}

	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	server := http.Server{
		Addr: ":8080",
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

	log.Fatal(server.ListenAndServe())
}
