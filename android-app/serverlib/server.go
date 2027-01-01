package main

/*
#include <stdlib.h>
*/
import "C"

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log"
	"math/rand"
	"net"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"net/url"
	"path/filepath"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"golang.org/x/net/proxy"
	"golang.org/x/time/rate"
)

var (
	currentSettings Settings
	settingsMutex   sync.RWMutex
)

//go:embed all:client
var embeddedClient embed.FS

var (
	baseDir       = "."
	serverStartMu sync.Mutex
	serverStarted bool
)

func dataPath(parts ...string) string {
	return filepath.Join(append([]string{baseDir}, parts...)...)
}

func settingsFile() string {
	return dataPath("config", "settings.json")
}

type TorrentSession struct {
	Torrent       *torrent.Torrent
	LastUsed      time.Time
	ActiveStreams int32
	ProbeMu       sync.Mutex
	ProbeCache    map[int]*ProbeResult
}

type ProbeStream struct {
	Index    int    `json:"index"` // absolute ffmpeg stream index
	Type     string `json:"type"`  // video | audio | subtitle
	Codec    string `json:"codec"`
	Profile  string `json:"profile,omitempty"`
	Language string `json:"language,omitempty"`
	Title    string `json:"title,omitempty"`
	Channels int    `json:"channels,omitempty"`
	Default  bool   `json:"default"`
}

type ProbeResult struct {
	Container string        `json:"container"`
	Duration  float64       `json:"duration"`
	Streams   []ProbeStream `json:"streams"`
}

type Settings struct {
	EnableProxy          bool   `json:"enableProxy"`
	ProxyURL             string `json:"proxyUrl"`
	EnableProwlarr       bool   `json:"enableProwlarr"`
	ProwlarrHost         string `json:"prowlarrHost"`
	ProwlarrApiKey       string `json:"prowlarrApiKey"`
	EnableJackett        bool   `json:"enableJackett"`
	JackettHost          string `json:"jackettHost"`
	JackettApiKey        string `json:"jackettApiKey"`
	SearchTimeoutSeconds int    `json:"searchTimeoutSeconds"`
	SkipTLSVerify        bool   `json:"skipTlsVerify"`
}

func searchTimeout() time.Duration {
	settingsMutex.RLock()
	defer settingsMutex.RUnlock()
	if currentSettings.SearchTimeoutSeconds > 0 {
		return time.Duration(currentSettings.SearchTimeoutSeconds) * time.Second
	}
	return 30 * time.Second
}

type ProxySettings struct {
	EnableProxy bool   `json:"enableProxy"`
	ProxyURL    string `json:"proxyUrl"`
}

type ProwlarrSettings struct {
	EnableProwlarr bool   `json:"enableProwlarr"`
	ProwlarrHost   string `json:"prowlarrHost"`
	ProwlarrApiKey string `json:"prowlarrApiKey"`
	// Shared search options, editable from either indexer tab
	SearchTimeoutSeconds int  `json:"searchTimeoutSeconds"`
	SkipTLSVerify        bool `json:"skipTlsVerify"`
}

type JackettSettings struct {
	EnableJackett bool   `json:"enableJackett"`
	JackettHost   string `json:"jackettHost"`
	JackettApiKey string `json:"jackettApiKey"`
	// Shared search options, editable from either indexer tab
	SearchTimeoutSeconds int  `json:"searchTimeoutSeconds"`
	SkipTLSVerify        bool `json:"skipTlsVerify"`
}

var (
	sessions  sync.Map
	usedPorts sync.Map
	portMutex sync.Mutex
)

type ringLogBuffer struct {
	mu    sync.Mutex
	lines []string
	max   int
}

func (b *ringLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, line := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		b.lines = append(b.lines, line)
	}
	if over := len(b.lines) - b.max; over > 0 {
		b.lines = b.lines[over:]
	}
	return len(p), nil
}

func (b *ringLogBuffer) Lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, len(b.lines))
	copy(out, b.lines)
	return out
}

var logBuffer = &ringLogBuffer{max: 500}

var (
	serverPort         = 3347
	ffmpegPath         string
	ffprobePath        string
	ffmpegAvailable    bool
	ffmpegVersion      string
	remuxSlots         chan struct{}
	loopbackAuthHeader string
)

func checkFFmpeg() {
	maxRemux := 3
	if v, err := strconv.Atoi(os.Getenv("SEEDSTREAM_MAX_REMUX")); err == nil && v > 0 {
		maxRemux = v
	}
	remuxSlots = make(chan struct{}, maxRemux)

	var err error
	ffmpegPath, err = exec.LookPath("ffmpeg")
	if err != nil {
		log.Println("ffmpeg not found in PATH - MKV remuxing and audio track selection disabled")
		return
	}
	ffprobePath, err = exec.LookPath("ffprobe")
	if err != nil {
		log.Println("ffprobe not found in PATH - MKV remuxing and audio track selection disabled")
		return
	}
	if out, verr := exec.Command(ffmpegPath, "-version").Output(); verr == nil {
		fields := strings.Fields(strings.SplitN(string(out), "\n", 2)[0])
		if len(fields) >= 3 {
			ffmpegVersion = fields[2]
		}
	}
	ffmpegAvailable = true
	log.Printf("ffmpeg %s detected - remuxing enabled (max %d concurrent, SEEDSTREAM_MAX_REMUX to change)", ffmpegVersion, maxRemux)
}

func capabilitiesHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	respondWithJSON(w, http.StatusOK, map[string]interface{}{
		"ffmpeg":  ffmpegAvailable,
		"version": ffmpegVersion,
	})
}

// ffmpeg reads torrent files through the stream endpoint so the input is
// seekable and partially-downloaded files work
func loopbackStreamURL(sessionID string, fileIndex int) string {
	return fmt.Sprintf("http://127.0.0.1:%d/api/v1/torrent/%s/stream/%d", serverPort, sessionID, fileIndex)
}

type limitedWriter struct {
	buf bytes.Buffer
	max int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.buf.Len() < l.max {
		l.buf.Write(p[:min(len(p), l.max-l.buf.Len())])
	}
	return len(p), nil
}

// Helper function to format file sizes
func formatSize(sizeInBytes float64) string {
	if sizeInBytes < 1024 {
		return fmt.Sprintf("%.0f B", sizeInBytes)
	}

	sizeInKB := sizeInBytes / 1024
	if sizeInKB < 1024 {
		return fmt.Sprintf("%.2f KB", sizeInKB)
	}

	sizeInMB := sizeInKB / 1024
	if sizeInMB < 1024 {
		return fmt.Sprintf("%.2f MB", sizeInMB)
	}

	sizeInGB := sizeInMB / 1024
	return fmt.Sprintf("%.2f GB", sizeInGB)
}

var proxyTransport = &http.Transport{
	TLSHandshakeTimeout:   10 * time.Second,
	ExpectContinueTimeout: 1 * time.Second,
	IdleConnTimeout:       30 * time.Second,
	MaxIdleConnsPerHost:   10,
}

// Basic auth for the whole app when SEEDSTREAM_AUTH_USERNAME and
// SEEDSTREAM_AUTH_PASSWORD are both set; a no-op otherwise
func basicAuthMiddleware(next http.Handler) http.Handler {
	username := os.Getenv("SEEDSTREAM_AUTH_USERNAME")
	password := os.Getenv("SEEDSTREAM_AUTH_PASSWORD")
	if username == "" || password == "" {
		return next
	}

	userHash := sha256.Sum256([]byte(username))
	passHash := sha256.Sum256([]byte(password))
	loopbackAuthHeader = "Basic " + base64.StdEncoding.EncodeToString([]byte(username+":"+password))
	log.Println("Basic authentication enabled (SEEDSTREAM_AUTH_USERNAME/SEEDSTREAM_AUTH_PASSWORD)")

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if ok {
			uh := sha256.Sum256([]byte(user))
			ph := sha256.Sum256([]byte(pass))
			userMatch := subtle.ConstantTimeCompare(userHash[:], uh[:]) == 1
			passMatch := subtle.ConstantTimeCompare(passHash[:], ph[:]) == 1
			if userMatch && passMatch {
				next.ServeHTTP(w, r)
				return
			}
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="SeedStream", charset="UTF-8"`)
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
	})
}

func copyHeadersOnRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("too many redirects")
	}
	for k, vv := range via[0].Header {
		if _, ok := req.Header[k]; !ok {
			req.Header[k] = vv
		}
	}
	return nil
}

func createSelectiveProxyClient() *http.Client {
	settingsMutex.RLock()
	enableProxy := currentSettings.EnableProxy
	proxyURL := currentSettings.ProxyURL
	skipVerify := currentSettings.SkipTLSVerify
	settingsMutex.RUnlock()

	timeout := searchTimeout()

	var tlsConfig *tls.Config
	if skipVerify {
		tlsConfig = &tls.Config{InsecureSkipVerify: true}
	}

	if !enableProxy {
		return &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				TLSHandshakeTimeout:   10 * time.Second,
				ExpectContinueTimeout: 1 * time.Second,
				IdleConnTimeout:       30 * time.Second,
				MaxIdleConnsPerHost:   10,
				TLSClientConfig:       tlsConfig,
			},
		}
	}
	// Reconfigure proxyTransport’s DialContext if URL changed:
	dialer, _ := createProxyDialer(proxyURL)
	proxyTransport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return dialer.Dial(network, addr)
	}
	proxyTransport.TLSClientConfig = tlsConfig
	// Drop any old idle conns after reconfiguration:
	proxyTransport.CloseIdleConnections()

	return &http.Client{
		Transport:     proxyTransport,
		Timeout:       timeout,
		CheckRedirect: copyHeadersOnRedirect,
	}
}

// Create a proxy dialer for SOCKS5
func createProxyDialer(proxyURL string) (proxy.Dialer, error) {
	proxyURLParsed, err := url.Parse(proxyURL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse proxy URL: %v", err)
	}

	// Extract auth information
	auth := &proxy.Auth{}
	if proxyURLParsed.User != nil {
		auth.User = proxyURLParsed.User.Username()
		if password, ok := proxyURLParsed.User.Password(); ok {
			auth.Password = password
		}
	}

	// Create a SOCKS5 dialer
	return proxy.SOCKS5("tcp", proxyURLParsed.Host, auth, proxy.Direct)
}

// Implement a port allocation function to prevent conflicts
func getAvailablePort() int {
	portMutex.Lock()
	defer portMutex.Unlock()

	// Try up to 50 times to find an unused port
	for i := 0; i < 50; i++ {
		// Generate a random port in the high range
		port := 10000 + rand.Intn(50000)

		// Check if this port is already in use by our app
		if _, exists := usedPorts.Load(port); !exists {
			// Mark this port as used
			usedPorts.Store(port, true)
			return port
		}
	}

	// If we can't find an available port, return a very high random port
	// as a last resort
	return 60000 + rand.Intn(5000)
}

// Release a port when we're done with it
func releasePort(port int) {
	portMutex.Lock()
	defer portMutex.Unlock()
	usedPorts.Delete(port)
}

// Build a torrent client using current proxy settings.
// Called only from getSharedClient (and its rebuild path): a single long-lived
// client serves all torrents, keeping the DHT routing table warm across
// metadata fetches instead of cold-booting one per magnet link.
func buildTorrentClient() (*torrent.Client, int, error) {
	settingsMutex.RLock()
	enableProxy := currentSettings.EnableProxy
	proxyURL := currentSettings.ProxyURL
	settingsMutex.RUnlock()

	config := torrent.NewDefaultClientConfig()
	config.DefaultStorage = storage.NewFile(dataPath("torrent-data"))
	port := getAvailablePort()
	config.ListenPort = port

	// Faster metadata discovery: dial peers more aggressively.
	config.NominalDialTimeout = 5 * time.Second
	config.DialRateLimiter = rate.NewLimiter(20, 20)

	if enableProxy {
		log.Println("Creating torrent client with proxy...")
		os.Setenv("ALL_PROXY", proxyURL)
		os.Setenv("SOCKS_PROXY", proxyURL)
		os.Setenv("HTTP_PROXY", proxyURL)
		os.Setenv("HTTPS_PROXY", proxyURL)

		proxyDialer, err := createProxyDialer(proxyURL)
		if err != nil {
			releasePort(port)
			return nil, port, fmt.Errorf("could not create proxy dialer: %v", err)
		}

		config.HTTPProxy = func(*http.Request) (*url.URL, error) {
			return url.Parse(proxyURL)
		}

		client, err := torrent.NewClient(config)
		if err != nil {
			releasePort(port)
			return nil, port, err
		}

		setValue(client, "dialerNetwork", func(ctx context.Context, network, addr string) (net.Conn, error) {
			return proxyDialer.Dial(network, addr)
		})

		return client, port, nil
	}

	log.Println("Creating torrent client without proxy...")
	os.Unsetenv("ALL_PROXY")
	os.Unsetenv("SOCKS_PROXY")
	os.Unsetenv("HTTP_PROXY")
	os.Unsetenv("HTTPS_PROXY")

	client, err := torrent.NewClient(config)
	if err != nil {
		releasePort(port)
		return nil, port, err
	}
	return client, port, nil
}

// Single shared torrent client for every torrent session. One warm client
// keeps the DHT routing table, UPnP port mapping and peer connections alive,
// so only the very first metadata fetch pays the full cold-start cost.
var (
	sharedClient     *torrent.Client
	sharedClientPort int
	sharedClientMu   sync.Mutex
)

func getSharedClient() (*torrent.Client, int, error) {
	sharedClientMu.Lock()
	defer sharedClientMu.Unlock()
	if sharedClient != nil {
		return sharedClient, sharedClientPort, nil
	}
	client, port, err := buildTorrentClient()
	if err != nil {
		return nil, port, err
	}
	sharedClient = client
	sharedClientPort = port
	return client, port, nil
}

// Close the shared client (dropping all sessions first). Used when proxy
// settings change so the next fetch rebuilds with the new network config.
func rebuildTorrentClient() {
	sharedClientMu.Lock()
	defer sharedClientMu.Unlock()
	if sharedClient == nil {
		return
	}
	sessions.Range(func(key, value interface{}) bool {
		teardownSession(key, value.(*TorrentSession))
		return true
	})
	sharedClient.Close()
	sharedClient = nil
	log.Println("Shared torrent client closed; a new one will be created on next use")
}

// Metadata cache: seedstream stores resolved metainfo per infohash, so the
// same magnet resolves instantly on repeat use. This mirrors how cloud
// drives (115/Quark/Thunder) resolve magnets so fast: they keep a massive
// infohash->metadata cache filled by DHT crawler clusters; we keep a local
// one filled by successful fetches.
func metadataCachePath(infoHashHex string) string {
	return dataPath("config", "metadata-cache", infoHashHex+".torrent")
}

func loadMetadataCache(infoHashHex string) []byte {
	data, err := os.ReadFile(metadataCachePath(infoHashHex))
	if err != nil {
		return nil
	}
	if len(data) == 0 || data[0] != 'd' {
		return nil
	}
	return data
}

func saveMetadataCache(t *torrent.Torrent) {
	cacheDir := dataPath("config", "metadata-cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return
	}
	infoHashHex := t.InfoHash().HexString()
	var buf bytes.Buffer
	mi := t.Metainfo()
	if err := mi.Write(&buf); err != nil {
		log.Printf("Failed to serialize metainfo for %s: %v", infoHashHex, err)
		return
	}
	tmpPath := metadataCachePath(infoHashHex) + ".tmp"
	if err := os.WriteFile(tmpPath, buf.Bytes(), 0o644); err != nil {
		return
	}
	if err := os.Rename(tmpPath, metadataCachePath(infoHashHex)); err != nil {
		os.Remove(tmpPath)
		return
	}
	log.Printf("Metadata cached for %s (%d bytes)", infoHashHex, buf.Len())
}

// Public .torrent caches serve metainfo straight over HTTP for known
// infohashes. Verified live: itorrents.org (HTTPS) and btcache.me. When one
// of them has the metadata we get it in ~1s instead of waiting for the DHT
// swarm; misses retry in the background without affecting the peer path.
func magnetCacheSources(infoHashHex string) []string {
	return []string{
		"https://itorrents.org/torrent/" + infoHashHex + ".torrent",
		"http://btcache.me/torrent/" + infoHashHex + ".torrent",
	}
}

func addTorrentFromCacheBytes(client *torrent.Client, data []byte) (*torrent.Torrent, error) {
	mi, err := metainfo.Load(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	t, _, err := client.AddTorrentSpec(torrent.TorrentSpecFromMetaInfo(mi))
	return t, err
}

// ---- ModelScope dataset magnet-metadata cache (shared cache) ----
// A token-protected ModelScope dataset acts as a shared infohash->metainfo
// cache: reads are a single HTTP GET (~1s), writes are fire-and-forget
// commits. This is the self-hosted equivalent of the cloud-drive metadata
// cache: every instance that resolves a magnet feeds the shared pool.
// Configured by env vars SEEDSTREAM_MS_ENDPOINT / SEEDSTREAM_MS_DATASET /
// SEEDSTREAM_MS_TOKEN, or config/ms-cache.json (the Android app writes it
// automatically from UpdateConfig). Disabled when dataset/token are absent.

const msMagnetCachePrefix = "seedstream/magnet-cache/"
const msMaxInlineBytes = 4 << 20

type msCacheConfig struct {
	Endpoint string `json:"endpoint"`
	Dataset  string `json:"dataset"`
	Token    string `json:"token"`
}

var (
	msCfgMu   sync.Mutex
	msCfg     *msCacheConfig
	msCfgDone bool
)

func msCacheConfigPath() string {
	return dataPath("config", "ms-cache.json")
}

func loadMSCacheConfig() *msCacheConfig {
	msCfgMu.Lock()
	defer msCfgMu.Unlock()
	if msCfgDone {
		return msCfg
	}
	msCfgDone = true
	cfg := &msCacheConfig{
		Endpoint: strings.TrimSpace(os.Getenv("SEEDSTREAM_MS_ENDPOINT")),
		Dataset:  strings.TrimSpace(os.Getenv("SEEDSTREAM_MS_DATASET")),
		Token:    strings.TrimSpace(os.Getenv("SEEDSTREAM_MS_TOKEN")),
	}
	if cfg.Endpoint == "" && cfg.Dataset == "" && cfg.Token == "" {
		if data, err := os.ReadFile(msCacheConfigPath()); err == nil {
			_ = json.Unmarshal(data, cfg)
		}
	}
	if cfg.Endpoint == "" {
		cfg.Endpoint = "https://www.modelscope.ai"
	}
	if cfg.Dataset == "" || cfg.Token == "" {
		return nil
	}
	msCfg = cfg
	log.Printf("MS magnet cache enabled: dataset=%s endpoint=%s", cfg.Dataset, cfg.Endpoint)
	return msCfg
}

func msCacheFileURL(cfg *msCacheConfig, infoHashHex string) string {
	return fmt.Sprintf("%s/api/v1/datasets/%s/repo?Source=SDK&Revision=master&FilePath=%s&View=False",
		strings.TrimRight(cfg.Endpoint, "/"), cfg.Dataset,
		url.QueryEscape(msMagnetCachePrefix+infoHashHex+".torrent"))
}

// fetchMSCache downloads cached metainfo for infohash; nil on miss/error.
func fetchMSCache(infoHashHex string) []byte {
	cfg := loadMSCacheConfig()
	if cfg == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, msCacheFileURL(cfg, infoHashHex), nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil || len(data) < 2 || data[0] != 'd' {
		return nil
	}
	if _, err := metainfo.Load(bytes.NewReader(data)); err != nil {
		return nil
	}
	return data
}

var (
	msUploadOnce sync.Once
	msUploadCh   = make(chan string, 128)
)

// enqueueMSUpload schedules an async commit of locally cached metainfo.
func enqueueMSUpload(infoHashHex string) {
	if loadMSCacheConfig() == nil {
		return
	}
	msUploadOnce.Do(func() { go msUploadWorker() })
	select {
	case msUploadCh <- infoHashHex:
	default:
		log.Printf("MS magnet cache upload queue full, skipping %s", infoHashHex)
	}
}

func msUploadWorker() {
	for infoHashHex := range msUploadCh {
		if err := uploadMetainfoToMS(infoHashHex); err != nil {
			log.Printf("MS magnet cache upload failed for %s: %v", infoHashHex, err)
		}
	}
}

func uploadMetainfoToMS(infoHashHex string) error {
	cfg := loadMSCacheConfig()
	if cfg == nil {
		return nil
	}
	data := loadMetadataCache(infoHashHex)
	if data == nil {
		return fmt.Errorf("no local cached metadata")
	}
	if len(data) > msMaxInlineBytes {
		return fmt.Errorf("metadata too large (%d bytes)", len(data))
	}
	payload := map[string]interface{}{
		"commit_message": "magnet-cache: " + infoHashHex,
		"actions": []map[string]interface{}{{
			"action":   "create",
			"path":     msMagnetCachePrefix + infoHashHex + ".torrent",
			"type":     "normal",
			"size":     len(data),
			"sha256":   "",
			"content":  base64.StdEncoding.EncodeToString(data),
			"encoding": "base64",
		}},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	u := fmt.Sprintf("%s/api/v1/repos/datasets/%s/commit/master", strings.TrimRight(cfg.Endpoint, "/"), cfg.Dataset)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Cookie", "m_session_id="+cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-ID", strconv.FormatInt(time.Now().UnixNano(), 16))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var out struct {
		Code    int
		Message string
		Success bool
	}
	if json.Unmarshal(respBody, &out) == nil && out.Code == 200 {
		log.Printf("MS magnet cache uploaded: %s (%d bytes)", infoHashHex, len(data))
		return nil
	}
	if strings.Contains(strings.ToLower(string(respBody)), "exist") {
		return nil // already cached remotely
	}
	return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
}

// Helper function to try to set a field value using reflection
// This is a bit hacky but might help override the client's dialer
func setValue(obj interface{}, fieldName string, value interface{}) {
	// This is a best-effort approach that may not work with all library versions
	defer func() {
		if r := recover(); r != nil {
			log.Printf("Warning: Could not set %s field: %v", fieldName, r)
		}
	}()

	reflectValue := reflect.ValueOf(obj).Elem()
	field := reflectValue.FieldByName(fieldName)

	if field.IsValid() && field.CanSet() {
		field.Set(reflect.ValueOf(value))
		log.Printf("Successfully set %s to use proxy", fieldName)
	}
}

// Loads settings from <baseDir>/config/settings.json, creating defaults on first run.
func loadSettings() error {
	if _, err := os.Stat(settingsFile()); os.IsNotExist(err) {
		log.Println("settings.json not found, creating default settings")
		defaultSettings := Settings{
			EnableProxy:    false,
			ProxyURL:       "",
			EnableProwlarr: false,
			ProwlarrHost:   "",
			ProwlarrApiKey: "",
			EnableJackett:  false,
			JackettHost:    "",
			JackettApiKey:  "",
		}
		if err := os.MkdirAll(dataPath("config"), 0755); err != nil {
			return fmt.Errorf("create config dir: %w", err)
		}
		f, err := os.Create(settingsFile())
		if err != nil {
			return fmt.Errorf("create settings.json: %w", err)
		}
		encoder := json.NewEncoder(f)
		encoder.SetIndent("", "  ")
		err = encoder.Encode(defaultSettings)
		f.Close()
		if err != nil {
			return fmt.Errorf("encode default settings: %w", err)
		}
		log.Println("Default settings created in settings.json")
	}

	f, err := os.Open(settingsFile())
	if err != nil {
		return fmt.Errorf("open settings.json: %w", err)
	}
	defer f.Close()

	var loaded Settings
	if err := json.NewDecoder(f).Decode(&loaded); err != nil {
		return fmt.Errorf("decode settings.json: %w", err)
	}

	settingsMutex.Lock()
	currentSettings = loaded
	settingsMutex.Unlock()
	return nil
}

//export StartSeedStream
func StartSeedStream(dataDir string, port int) int {
	serverStartMu.Lock()
	defer serverStartMu.Unlock()
	if serverStarted {
		return 0
	}

	// 重要：dataDir 来自 JNI（GetStringUTFChars 的缓冲区），JNI 侧在 StartSeedStream 返回后
	// 会立刻 ReleaseStringUTFChars 释放它。Go 字符串不会拷贝，必须在这里克隆一份，
	// 否则 baseDir 变成悬空指针，后续添加种子时存储路径会读到乱码（表现为 /stream 返回 0 字节）。
	baseDir = strings.Clone(dataDir)
	serverPort = port
	log.SetOutput(io.MultiWriter(os.Stderr, logBuffer))
	log.Printf("StartSeedStream: dataDir=%s port=%d", dataDir, port)

	if err := os.MkdirAll(dataPath("config"), 0755); err != nil {
		log.Printf("mkdir config failed: %v", err)
		return 10
	}
	if err := os.MkdirAll(dataPath("torrent-data"), 0755); err != nil {
		log.Printf("mkdir torrent-data failed: %v", err)
		return 11
	}
	if err := loadSettings(); err != nil {
		log.Printf("load settings failed: %v", err)
		return 12
	}

	checkFFmpeg()
	rand.Seed(time.Now().UnixNano())
	setGlobalProxy()

	http.HandleFunc("/api/v1/torrent/add", addTorrentHandler)
	http.HandleFunc("/api/v1/torrent/", torrentHandler)
	http.HandleFunc("/api/v1/settings", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			settingsMutex.RLock()
			snapshot := currentSettings
			settingsMutex.RUnlock()

			resp := struct {
				Settings
				ProwlarrApiKeySet bool `json:"prowlarrApiKeySet"`
				JackettApiKeySet  bool `json:"jackettApiKeySet"`
			}{snapshot, snapshot.ProwlarrApiKey != "", snapshot.JackettApiKey != ""}
			resp.ProwlarrApiKey = ""
			resp.JackettApiKey = ""
			respondWithJSON(w, http.StatusOK, resp)
		} else {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	})
	http.HandleFunc("/api/v1/settings/proxy", saveProxySettingsHandler)
	http.HandleFunc("/api/v1/settings/prowlarr", saveProwlarrSettingsHandler)
	http.HandleFunc("/api/v1/settings/jackett", saveJackettSettingsHandler)
	http.HandleFunc("/api/v1/prowlarr/search", searchFromProwlarr)
	http.HandleFunc("/api/v1/jackett/search", searchFromJackett)
	http.HandleFunc("/api/v1/prowlarr/test", testProwlarrConnection)
	http.HandleFunc("/api/v1/jackett/test", testJackettConnection)
	http.HandleFunc("/api/v1/proxy/test", testProxyConnection)
	http.HandleFunc("/api/v1/torrent/convert", convertTorrentToMagnetHandler)
	http.HandleFunc("/api/v1/logs", logsHandler)
	http.HandleFunc("/api/v1/sessions", sessionsHandler)
	http.HandleFunc("/api/v1/cache/purge", purgeCacheHandler)
	http.HandleFunc("/api/v1/capabilities", capabilitiesHandler)

	// Serve the embedded web client (no-cache so UI updates aren't stuck behind stale assets)
	subFS, err := fs.Sub(embeddedClient, "client")
	if err != nil {
		log.Printf("embedded client missing: %v", err)
		return 13
	}
	fileServer := http.FileServer(http.FS(subFS))
	noCacheFiles := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		fileServer.ServeHTTP(w, r)
	})
	http.Handle("/", noCacheFiles)
	http.Handle("/client/", http.StripPrefix("/client/", noCacheFiles))

	go cleanupSessions()

	// Bind loopback only: everything runs on-device
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		log.Printf("listen 127.0.0.1:%d failed: %v", port, err)
		return 20
	}
	srv := &http.Server{Handler: basicAuthMiddleware(http.DefaultServeMux)}
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("embedded server stopped: %v", err)
		}
	}()
	serverStarted = true
	log.Printf("SeedStream embedded server listening on 127.0.0.1:%d", port)
	return 0
}

// Required empty main for -buildmode=c-shared.
func main() {}

// Set up global proxy for all Go HTTP calls
func setGlobalProxy() {
	settingsMutex.RLock()
	enableProxy := currentSettings.EnableProxy
	proxyURL := currentSettings.ProxyURL
	settingsMutex.RUnlock()

	if !enableProxy {
		log.Println("Proxy is disabled, not setting global HTTP proxy.")
		return
	}

	proxyDialer, err := createProxyDialer(proxyURL)
	if err != nil {
		log.Printf("Warning: Could not create proxy dialer: %v", err)
		return
	}

	httpTransport, ok := http.DefaultTransport.(*http.Transport)
	if ok {
		httpTransport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			return proxyDialer.Dial(network, addr)
		}
		log.Printf("Successfully configured SOCKS5 proxy for all HTTP traffic: %s", proxyURL)
	} else {
		log.Println("⚠️ Warning: Could not override HTTP transport")
	}
}

// Default public trackers injected when a magnet link has no tr= parameters.
// Only public trackers are added; infohash (xt) is unchanged.
// Sourced from ngosang/trackerslist (best tier) + long-standing fallbacks.
// More trackers => more peers => faster metadata (BEP-9) discovery.
var defaultTrackers = []string{
	"udp://open.stealth.si:80/announce",
	"udp://tracker.opentrackr.org:1337/announce",
	"udp://tracker.torrent.eu.org:451/announce",
	"udp://open.demonii.com:1337/announce",
	"udp://open.tracker.cl:1337/announce",
	"udp://exodus.desync.com:6969/announce",
	"http://tracker.qu.ax:6969/announce",
	"udp://tracker.theoks.net:6969/announce",
	"udp://tracker-udp.gbitt.info:80/announce",
	"udp://tracker.startwork.cv:1337/announce",
	"udp://tracker.bittor.pw:1337/announce",
	"udp://tracker.corpscorp.online:80/announce",
	"http://tracker.dler.org:6969/announce",
	"http://tracker.dler.com:6969/announce",
	"http://tracker2.dler.org:80/announce",
	"udp://explodie.org:6969/announce",
	"https://tracker.aburaya.live:443/announce",
	"https://track3r.site:443/announce",
	"https://t1.hloli.org:443/announce",
	"http://tracker.edkj.club:6969/announce",
	"http://tracker.openbittorrent.com:80/announce",
}

func ensureTrackers(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	if len(q["tr"]) == 0 {
		for _, tr := range defaultTrackers {
			q.Add("tr", tr)
		}
		u.RawQuery = q.Encode()
	}
	return u.String()
}

func torrentMetaInfoToMagnet(mi *metainfo.MetaInfo) string {
	m := fmt.Sprintf("magnet:?xt=urn:btih:%s", mi.HashInfoBytes().String())
	if info, err := mi.UnmarshalInfo(); err == nil {
		m += "&dn=" + url.QueryEscape(info.Name)
	}
	for _, tier := range mi.AnnounceList {
		for _, tracker := range tier {
			m += "&tr=" + url.QueryEscape(tracker)
		}
	}
	return m
}

// Single-flight metadata fetch per infohash. The fetch itself runs in its own
// goroutine so a browser refresh/close does not kill metadata download; a
// subsequent request joins the same in-flight fetch.
type inflightFetch struct {
	done      chan struct{}
	key       string
	magnet    string
	sessionID string
	status    int
	errMsg    string
}

var (
	inflightMu sync.Mutex
	inflight   = map[string]*inflightFetch{}
)

func runTorrentFetch(f *inflightFetch) {
	defer func() {
		if rec := recover(); rec != nil {
			f.status = http.StatusInternalServerError
			f.errMsg = fmt.Sprintf("Internal error while fetching metadata: %v", rec)
			log.Printf("Recovered panic during metadata fetch for %s: %v", f.key, rec)
		}
		inflightMu.Lock()
		delete(inflight, f.key)
		inflightMu.Unlock()
		close(f.done)
	}()

	client, _, err := getSharedClient()
	if err != nil {
		f.status = http.StatusInternalServerError
		f.errMsg = "Failed to create torrent client"
		return
	}

	cached := loadMetadataCache(f.key)
	var t *torrent.Torrent
	var msFetched int32
	if cached != nil {
		log.Printf("Metadata cache hit for %s", f.key)
		t, err = addTorrentFromCacheBytes(client, cached)
	} else {
		t, err = client.AddMagnet(f.magnet)
	}
	if err != nil {
		f.status = http.StatusBadRequest
		f.errMsg = "Invalid magnet url"
		return
	}
	log.Printf("Torrent added: %s", t.InfoHash().HexString())

	if cached == nil {
		// Ask public .torrent caches in parallel; on a hit the metadata
		// arrives over HTTP in seconds, bypassing slow DHT discovery.
		t.AddSources(magnetCacheSources(f.key))
		// MS dataset shared cache: parallel fast path, merges metainfo the
		// moment it arrives so GotInfo fires without waiting for the swarm.
		if loadMSCacheConfig() != nil {
			go func(key string, tr *torrent.Torrent) {
				defer func() {
					if r := recover(); r != nil {
						log.Printf("MS cache merge panic for %s: %v", key, r)
					}
				}()
				if data := fetchMSCache(key); data != nil {
					atomic.StoreInt32(&msFetched, 1)
					mi, e := metainfo.Load(bytes.NewReader(data))
					if e != nil {
						return
					}
					if e := tr.MergeSpec(torrent.TorrentSpecFromMetaInfo(mi)); e != nil {
						log.Printf("MS cache merge failed for %s: %v", key, e)
						return
					}
					log.Printf("MS magnet cache hit for %s", key)
				}
			}(f.key, t)
		}
	}

	select {
	case <-t.GotInfo():
		log.Printf("Successfully got torrent info for %s", t.InfoHash().HexString())
	case <-time.After(3 * time.Minute):
		t.Drop()
		log.Printf("Metadata fetch timed out (3m) for %s", f.key)
		f.status = http.StatusGatewayTimeout
		f.errMsg = "3 minutes without metadata. If this is a private (PT) torrent, its tracker URL (tr=... with passkey) or original .torrent file is required."
		return
	}

	if cached == nil {
		saveMetadataCache(t)
		if atomic.LoadInt32(&msFetched) == 0 {
			enqueueMSUpload(f.key)
		}
	}

	sessionID := t.InfoHash().HexString()
	sessions.Store(sessionID, &TorrentSession{
		Torrent:    t,
		LastUsed:   time.Now(),
		ProbeCache: map[int]*ProbeResult{},
	})
	log.Printf("Session ready: %s (files=%d)", sessionID, len(t.Files()))
	f.sessionID = sessionID
	f.status = http.StatusOK
}

// Handler to add a torrent using a magnet link
func addTorrentHandler(w http.ResponseWriter, r *http.Request) {
	var request struct{ Magnet string }
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request"})
		return
	}

	magnet := html.UnescapeString(strings.TrimSpace(request.Magnet))
	if magnet == "" {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "No magnet link provided"})
		return
	}

	if strings.HasPrefix(magnet, "http") {
		httpClient := createSelectiveProxyClient()
		httpClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		}
		req, err := http.NewRequest("GET", magnet, nil)
		if err != nil {
			respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid URL: " + err.Error()})
			return
		}
		req.Header.Set("User-Agent", "Mozilla/5.0")
		resp, err := httpClient.Do(req)
		if err != nil {
			respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Failed to download URL: " + err.Error()})
			return
		}
		defer resp.Body.Close()

		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			location := resp.Header.Get("Location")
			if strings.HasPrefix(location, "magnet:") {
				magnet = html.UnescapeString(location)
			} else {
				respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "URL redirects to non-magnet content"})
				return
			}
		} else if resp.StatusCode == http.StatusOK {
			// Handle direct .torrent downloads (many indexers serve bencode instead of a magnet)
			body, err := io.ReadAll(io.LimitReader(resp.Body, 50<<20))
			if err != nil || len(body) == 0 || body[0] != 'd' {
				respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "URL did not return a magnet link or a .torrent file"})
				return
			}
			mi, err := metainfo.Load(bytes.NewReader(body))
			if err != nil {
				respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid .torrent file: " + err.Error()})
				return
			}
			magnet = torrentMetaInfoToMagnet(mi)
			log.Printf("Converted .torrent URL to magnet: %s", magnet)
		} else {
			respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("URL returned status %d", resp.StatusCode)})
			return
		}
	}

	magnet = ensureTrackers(magnet)
	if !strings.HasPrefix(magnet, "magnet:") {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid magnet link"})
		return
	}

	m, err := metainfo.ParseMagnetUri(magnet)
	if err != nil {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Cannot parse magnet link: " + err.Error()})
		return
	}
	key := m.InfoHash.HexString()

	if existing, ok := sessions.Load(key); ok {
		session := existing.(*TorrentSession)
		session.LastUsed = time.Now()
		log.Printf("Reusing session: %s", key)
		respondWithJSON(w, http.StatusOK, map[string]string{"sessionId": key, "magnet": magnet})
		return
	}

	inflightMu.Lock()
	f, exists := inflight[key]
	if !exists {
		f = &inflightFetch{
			done:   make(chan struct{}),
			key:    key,
			magnet: magnet,
			status: http.StatusOK,
		}
		inflight[key] = f
		go runTorrentFetch(f)
	} else {
		log.Printf("Joining in-flight metadata fetch for %s", key)
	}
	inflightMu.Unlock()

	select {
	case <-f.done:
		if f.status != http.StatusOK {
			respondWithJSON(w, f.status, map[string]string{"error": f.errMsg})
			return
		}
		respondWithJSON(w, http.StatusOK, map[string]string{"sessionId": f.sessionID, "magnet": f.magnet})
	case <-r.Context().Done():
		log.Printf("Client disconnected while waiting for %s; background metadata fetch continues", key)
	}
}

// Torrent handler to serve torrent files and stream content
func torrentHandler(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 5 {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid path"})
		return
	}
	sessionID := parts[4]

	sessionValue, ok := sessions.Load(sessionID)
	if !ok {
		respondWithJSON(w, http.StatusNotFound, map[string]string{
			"error": "Session not found",
			"id":    sessionID,
		})
		return
	}
	session := sessionValue.(*TorrentSession)
	session.LastUsed = time.Now()

	// Files() panics if metadata never arrived
	if session.Torrent.Info() == nil {
		respondWithJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "Torrent metadata not available yet",
		})
		return
	}

	if len(parts) > 6 && parts[5] == "probe" {
		handleProbe(w, r, session, sessionID, parts[6])
		return
	}
	if len(parts) > 6 && parts[5] == "remux" {
		handleRemux(w, r, session, sessionID, parts[6])
		return
	}

	// If there's a streaming request, handle it
	if len(parts) > 5 && parts[5] == "stream" { // Changed from parts[4] to parts[5]
		if len(parts) < 7 { // Changed from 6 to 7
			http.Error(w, "Invalid stream path", http.StatusBadRequest)
			return
		}

		fileIndexString := parts[6]
		// remove .vtt from fileIndex if it exists
		fileIndexString = strings.TrimSuffix(fileIndexString, ".vtt")

		fileIndex, err := strconv.Atoi(fileIndexString)

		if err != nil {
			http.Error(w, "Invalid file index", http.StatusBadRequest)
			return
		}

		if fileIndex < 0 || fileIndex >= len(session.Torrent.Files()) {
			http.Error(w, "File index out of range", http.StatusBadRequest)
			return
		}

		file := session.Torrent.Files()[fileIndex]

		// Set appropriate Content-Type based on file extension
		fileName := file.DisplayPath()
		extension := strings.ToLower(filepath.Ext(fileName))

		log.Printf("Streaming file: %s (type: %s)", fileName, extension)

		// video.js switches media requests to CORS mode when text tracks are attached
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Expose-Headers", "Content-Range, Accept-Ranges, Content-Length")

		switch extension {
		case ".mp4":
			w.Header().Set("Content-Type", "video/mp4")
		case ".webm":
			w.Header().Set("Content-Type", "video/webm")
		case ".mkv":
			w.Header().Set("Content-Type", "video/x-matroska")
		case ".avi":
			w.Header().Set("Content-Type", "video/x-msvideo")
		case ".srt":
			// For SRT, convert to VTT on-the-fly if requested as VTT
			if r.URL.Query().Get("format") == "vtt" {
				w.Header().Set("Content-Type", "text/vtt")

				// Read the SRT file with size limit
				reader := file.NewReader()
				defer reader.Close()
				// Wrap with limiting reader to prevent memory issues (10MB max)
				limitReader := io.LimitReader(reader, 10*1024*1024) // 10MB limit for subtitles
				srtBytes, err := io.ReadAll(limitReader)
				if err != nil {
					http.Error(w, "Failed to read subtitle file", http.StatusInternalServerError)
					return
				}

				// Convert from SRT to VTT
				vttBytes := convertSRTtoVTT(srtBytes)
				w.Write(vttBytes)
				return
			} else {
				w.Header().Set("Content-Type", "text/plain")
			}
		case ".vtt":
			w.Header().Set("Content-Type", "text/vtt")
		case ".sub":
			w.Header().Set("Content-Type", "text/plain")
		default:
			w.Header().Set("Content-Type", "application/octet-stream")
		}

		// Stream the file
		reader := file.NewReader()
		// ServeContent will close the reader when done but we need to
		// ensure it gets closed if there's a panic or other error
		defer func() {
			if closer, ok := reader.(io.Closer); ok {
				closer.Close()
			}
		}()
		// keep the session off the idle GC while this response is open
		atomic.AddInt32(&session.ActiveStreams, 1)
		defer atomic.AddInt32(&session.ActiveStreams, -1)
		http.ServeContent(w, r, fileName, time.Time{}, reader)
		return
	}

	// If we get here, just return file list
	var files []map[string]interface{}
	for i, file := range session.Torrent.Files() {
		files = append(files, map[string]interface{}{
			"index": i,
			"name":  file.DisplayPath(),
			"size":  file.Length(),
		})
	}

	respondWithJSON(w, http.StatusOK, files)
}

// Add a function to convert SRT to VTT format
func convertSRTtoVTT(srtBytes []byte) []byte {
	// a BOM after the WEBVTT header breaks cue parsing
	srtBytes = bytes.TrimPrefix(srtBytes, []byte{0xEF, 0xBB, 0xBF})
	srtContent := strings.ReplaceAll(string(srtBytes), "\r\n", "\n")

	var vtt strings.Builder
	vtt.WriteString("WEBVTT\n\n")

	for _, block := range strings.Split(srtContent, "\n\n") {
		lines := strings.Split(strings.TrimSpace(block), "\n")
		if len(lines) == 0 || lines[0] == "" {
			continue
		}
		if _, err := strconv.Atoi(strings.TrimSpace(lines[0])); err == nil {
			lines = lines[1:]
		}
		if len(lines) == 0 || !strings.Contains(lines[0], "-->") {
			continue
		}
		// SRT: 00:00:20,000 --> 00:00:24,400
		// VTT: 00:00:20.000 --> 00:00:24.400
		vtt.WriteString(strings.ReplaceAll(lines[0], ",", "."))
		vtt.WriteString("\n")
		for _, textLine := range lines[1:] {
			vtt.WriteString(textLine)
			vtt.WriteString("\n")
		}
		vtt.WriteString("\n")
	}

	return []byte(vtt.String())
}

// Helper function to respond with JSON
func respondWithJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}

// Update cleanupSessions with safer reflection
func cleanupSessions() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for range ticker.C {
		log.Printf("Checking for unused sessions...")
		sessions.Range(func(key, value interface{}) bool {
			session := value.(*TorrentSession)

			// never reap a session with an open stream response
			if atomic.LoadInt32(&session.ActiveStreams) > 0 {
				session.LastUsed = time.Now()
				return true
			}

			if time.Since(session.LastUsed) > 15*time.Minute {
				teardownSession(key, session)
				log.Printf("Removed unused session: %s", key)
			}
			return true
		})
		runtime.GC()
	}
}

// reads block until the header pieces arrive, hence the generous timeout
func runFFprobe(ctx context.Context, streamURL string) (*ProbeResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	args := []string{"-v", "error", "-of", "json", "-show_format", "-show_streams",
		"-probesize", "16M", "-analyzeduration", "20M"}
	if loopbackAuthHeader != "" {
		args = append(args, "-headers", "Authorization: "+loopbackAuthHeader+"\r\n")
	}
	args = append(args, streamURL)

	cmd := exec.CommandContext(ctx, ffprobePath, args...)
	var stdout bytes.Buffer
	stderr := &limitedWriter{max: 4096}
	cmd.Stdout = &stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("ffprobe: %v (%s)", err, strings.TrimSpace(stderr.buf.String()))
	}

	var raw struct {
		Format struct {
			FormatName string `json:"format_name"`
			Duration   string `json:"duration"`
		} `json:"format"`
		Streams []struct {
			Index       int               `json:"index"`
			CodecType   string            `json:"codec_type"`
			CodecName   string            `json:"codec_name"`
			Profile     string            `json:"profile"`
			Channels    int               `json:"channels"`
			Tags        map[string]string `json:"tags"`
			Disposition struct {
				Default int `json:"default"`
			} `json:"disposition"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &raw); err != nil {
		return nil, fmt.Errorf("ffprobe output parse: %v", err)
	}

	result := &ProbeResult{Container: raw.Format.FormatName}
	result.Duration, _ = strconv.ParseFloat(raw.Format.Duration, 64)
	for _, s := range raw.Streams {
		ps := ProbeStream{
			Index:    s.Index,
			Type:     s.CodecType,
			Codec:    s.CodecName,
			Profile:  s.Profile,
			Channels: s.Channels,
			Default:  s.Disposition.Default == 1,
		}
		if s.Tags != nil {
			ps.Language = s.Tags["language"]
			ps.Title = s.Tags["title"]
		}
		result.Streams = append(result.Streams, ps)
	}
	return result, nil
}

func handleProbe(w http.ResponseWriter, r *http.Request, session *TorrentSession, sessionID, indexStr string) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if !ffmpegAvailable {
		respondWithJSON(w, http.StatusNotImplemented, map[string]string{"error": "ffmpeg is not installed on the server"})
		return
	}

	fileIndex, err := strconv.Atoi(indexStr)
	if err != nil || fileIndex < 0 || fileIndex >= len(session.Torrent.Files()) {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid file index"})
		return
	}

	session.ProbeMu.Lock()
	cached := session.ProbeCache[fileIndex]
	session.ProbeMu.Unlock()
	if cached != nil {
		respondWithJSON(w, http.StatusOK, cached)
		return
	}

	result, err := runFFprobe(r.Context(), loopbackStreamURL(sessionID, fileIndex))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			respondWithJSON(w, http.StatusGatewayTimeout, map[string]string{"error": "Timed out reading media metadata - the torrent may still be fetching its first pieces, retry shortly"})
			return
		}
		log.Printf("Probe failed for session %s file %d: %v", sessionID, fileIndex, err)
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to analyze media file"})
		return
	}

	session.ProbeMu.Lock()
	if session.ProbeCache == nil {
		session.ProbeCache = map[int]*ProbeResult{}
	}
	session.ProbeCache[fileIndex] = result
	session.ProbeMu.Unlock()

	respondWithJSON(w, http.StatusOK, result)
}

// Stream-copy remux into progressive fragmented MP4. ?audio=N picks an
// audio track, ?t=S restarts from an offset.
func handleRemux(w http.ResponseWriter, r *http.Request, session *TorrentSession, sessionID, indexStr string) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if !ffmpegAvailable {
		respondWithJSON(w, http.StatusNotImplemented, map[string]string{"error": "ffmpeg is not installed on the server"})
		return
	}

	fileIndex, err := strconv.Atoi(indexStr)
	if err != nil || fileIndex < 0 || fileIndex >= len(session.Torrent.Files()) {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid file index"})
		return
	}

	// params end up in the ffmpeg argv, numeric only
	audioStream := -1
	if a := r.URL.Query().Get("audio"); a != "" {
		audioStream, err = strconv.Atoi(a)
		if err != nil || audioStream < 0 || audioStream > 512 {
			respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid audio stream index"})
			return
		}
	}
	startSeconds := 0.0
	if t := r.URL.Query().Get("t"); t != "" {
		startSeconds, err = strconv.ParseFloat(t, 64)
		if err != nil || startSeconds < 0 || startSeconds > 360000 {
			respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid start time"})
			return
		}
	}

	select {
	case remuxSlots <- struct{}{}:
		defer func() { <-remuxSlots }()
	default:
		respondWithJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Too many active streams - try again shortly"})
		return
	}

	atomic.AddInt32(&session.ActiveStreams, 1)
	defer atomic.AddInt32(&session.ActiveStreams, -1)

	videoCodec := ""
	session.ProbeMu.Lock()
	if probe := session.ProbeCache[fileIndex]; probe != nil {
		for _, s := range probe.Streams {
			if s.Type == "video" {
				videoCodec = s.Codec
				break
			}
		}
	}
	session.ProbeMu.Unlock()

	args := []string{"-v", "error"}
	if loopbackAuthHeader != "" {
		args = append(args, "-headers", "Authorization: "+loopbackAuthHeader+"\r\n")
	}
	if startSeconds > 0 {
		args = append(args, "-ss", strconv.FormatFloat(startSeconds, 'f', 3, 64))
	}
	args = append(args, "-i", loopbackStreamURL(sessionID, fileIndex), "-map", "0:v:0")
	if audioStream >= 0 {
		args = append(args, "-map", fmt.Sprintf("0:%d", audioStream))
	} else {
		args = append(args, "-map", "0:a:0?")
	}
	args = append(args, "-c", "copy", "-sn")
	if videoCodec == "hevc" {
		args = append(args, "-tag:v", "hvc1") // Safari rejects the default hev1 tag
	}
	args = append(args,
		"-avoid_negative_ts", "make_zero",
		"-movflags", "frag_keyframe+empty_moov+default_base_moof",
		"-f", "mp4", "pipe:1",
	)

	// client disconnect cancels the context and kills ffmpeg
	cmd := exec.CommandContext(r.Context(), ffmpegPath, args...)
	cmd.WaitDelay = 3 * time.Second
	stderr := &limitedWriter{max: 4096}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to start remux"})
		return
	}
	if err := cmd.Start(); err != nil {
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to start ffmpeg"})
		return
	}
	log.Printf("Remux started for session %s file %d (audio=%d t=%.1f)", sessionID, fileIndex, audioStream, startSeconds)

	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Accept-Ranges", "none")
	w.Header().Set("Cache-Control", "no-store")
	io.Copy(w, stdout)

	if err := cmd.Wait(); err != nil && r.Context().Err() == nil {
		log.Printf("ffmpeg remux for session %s file %d exited: %v (%s)", sessionID, fileIndex, err, strings.TrimSpace(stderr.buf.String()))
	}
}

func teardownSession(key interface{}, session *TorrentSession) {
	// The client is shared across sessions and must stay alive; only drop
	// this session's torrent from it. DHT routing table stays warm.
	if session.Torrent != nil {
		session.Torrent.Drop()
	}
	sessions.Delete(key)
}

func logsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	respondWithJSON(w, http.StatusOK, map[string]interface{}{"lines": logBuffer.Lines()})
}

func sessionsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	list := []map[string]interface{}{}
	sessions.Range(func(key, value interface{}) bool {
		session := value.(*TorrentSession)
		entry := map[string]interface{}{
			"id":       key,
			"name":     "(fetching metadata)",
			"size":     int64(0),
			"complete": int64(0),
			"peers":    0,
		}
		if t := session.Torrent; t != nil && t.Info() != nil {
			stats := t.Stats()
			entry["name"] = t.Name()
			entry["size"] = t.Length()
			entry["complete"] = t.BytesCompleted()
			entry["peers"] = stats.ActivePeers
		}
		list = append(list, entry)
		return true
	})
	respondWithJSON(w, http.StatusOK, list)
}

func dirSize(path string) int64 {
	var total int64
	filepath.Walk(path, func(_ string, info os.FileInfo, err error) error {
		if err == nil && info != nil && !info.IsDir() {
			total += info.Size()
		}
		return nil
	})
	return total
}

// stops every session and wipes torrent-data; nothing else ever deletes it
func purgeCacheHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	sessions.Range(func(key, value interface{}) bool {
		teardownSession(key, value.(*TorrentSession))
		log.Printf("Purged session: %s", key)
		return true
	})

	dataDir := dataPath("torrent-data")
	freed := dirSize(dataDir)

	entries, err := os.ReadDir(dataDir)
	if err != nil && !os.IsNotExist(err) {
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to read cache directory: " + err.Error()})
		return
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(dataDir, entry.Name())); err != nil {
			respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to delete " + entry.Name() + ": " + err.Error()})
			return
		}
	}

	log.Printf("Cache purged, freed %s", formatSize(float64(freed)))
	respondWithJSON(w, http.StatusOK, map[string]interface{}{
		"message":    "Cache purged",
		"freedBytes": freed,
		"freed":      formatSize(float64(freed)),
	})
}

// Test the proxy connection
func testProwlarrConnection(w http.ResponseWriter, r *http.Request) {
	// Add CORS headers
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")

	// Handle preflight requests
	if r.Method == "OPTIONS" {
		return
	}

	var settings ProwlarrSettings
	if err := json.NewDecoder(r.Body).Decode(&settings); err != nil {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request body"})
		return
	}

	prowlarrHost := settings.ProwlarrHost
	prowlarrApiKey := settings.ProwlarrApiKey

	// The UI never sees stored keys, so an empty key means "test with the stored one"
	if prowlarrApiKey == "" {
		settingsMutex.RLock()
		prowlarrApiKey = currentSettings.ProwlarrApiKey
		settingsMutex.RUnlock()
	}

	if prowlarrHost == "" || prowlarrApiKey == "" {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Prowlarr host or API key not set"})
		return
	}

	client := createSelectiveProxyClient()
	testURL := fmt.Sprintf("%s/api/v1/system/status", prowlarrHost)

	req, err := http.NewRequest("GET", testURL, nil)
	if err != nil {
		log.Printf("Error creating request: %v", err)
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	req.Header.Set("X-Api-Key", prowlarrApiKey)
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("Error making request to Prowlarr: %v", err)
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to connect to Prowlarr: " + err.Error()})
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		respondWithJSON(w, resp.StatusCode, map[string]string{"error": fmt.Sprintf("Prowlarr returned status %d", resp.StatusCode)})
		return
	}

	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Printf("Error reading response: %v", err)
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to read Prowlarr response"})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(responseBody)
}

// Search from Prowlarr
func searchFromProwlarr(w http.ResponseWriter, r *http.Request) {
	// Add CORS headers
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Prowlarr-Host, X-Api-Key")

	// Handle preflight requests
	if r.Method == "OPTIONS" {
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	query := r.URL.Query().Get("q")
	if query == "" {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "No search query provided"})
		return
	}

	// search movies in prowlarr
	settingsMutex.RLock()
	prowlarrHost := currentSettings.ProwlarrHost
	prowlarrApiKey := currentSettings.ProwlarrApiKey
	settingsMutex.RUnlock()

	if prowlarrHost == "" || prowlarrApiKey == "" {
		http.Error(w, "Prowlarr host or API key not set", http.StatusBadRequest)
		return
	}

	// Use the client that bypasses proxy for Prowlarr
	client := createSelectiveProxyClient()

	// Prowlarr search endpoint - looking for movie torrents
	searchURL := fmt.Sprintf("%s/api/v1/search?query=%s&limit=10", prowlarrHost, url.QueryEscape(query))

	req, err := http.NewRequest("GET", searchURL, nil)
	if err != nil {
		log.Printf("Error creating request: %v", err)
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	req.Header.Set("X-Api-Key", prowlarrApiKey)
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("Error making request to Prowlarr: %v", err)
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to connect to Prowlarr: " + err.Error()})
		return
	}
	defer resp.Body.Close()

	// Read the response body
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Printf("Error reading response: %v", err)
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to read Prowlarr response"})
		return
	}

	if resp.StatusCode != http.StatusOK {
		respondWithJSON(w, resp.StatusCode, map[string]string{"error": fmt.Sprintf("Prowlarr returned status %d: %s", resp.StatusCode, string(body))})
		return
	}

	// Parse the JSON response and process the results
	var results []map[string]interface{}
	if err := json.Unmarshal(body, &results); err != nil {
		log.Printf("Error parsing JSON: %v", err)
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to parse Prowlarr response"})
		return
	}

	// Process the results to make them more usable by the frontend
	var processedResults []map[string]interface{}
	for _, result := range results {
		// Get title and download URL
		title, hasTitle := result["title"].(string)
		downloadUrl, hasDownloadUrl := result["downloadUrl"].(string)

		// Magnet URL might be present in some results
		magnetUrl, hasMagnet := result["magnetUrl"].(string)

		if !hasTitle || title == "" {
			// Skip results without titles
			continue
		}

		// We need at least one of download URL or magnet URL
		if (!hasDownloadUrl || downloadUrl == "") && (!hasMagnet || magnetUrl == "") {
			continue
		}

		// Create a simplified result object with just what we need
		processedResult := map[string]interface{}{
			"title": title,
		}

		// Prefer magnet URLs if available directly
		if hasMagnet && magnetUrl != "" {
			processedResult["magnetUrl"] = magnetUrl
			processedResult["directMagnet"] = true
		} else if hasDownloadUrl && downloadUrl != "" {
			processedResult["downloadUrl"] = downloadUrl
			processedResult["directMagnet"] = false
		}

		// Include optional fields if they exist
		if size, ok := result["size"].(float64); ok {
			processedResult["size"] = formatSize(size)
		}

		if seeders, ok := result["seeders"].(float64); ok {
			processedResult["seeders"] = seeders
		}

		if leechers, ok := result["leechers"].(float64); ok {
			processedResult["leechers"] = leechers
		}

		if indexer, ok := result["indexer"].(string); ok {
			processedResult["indexer"] = indexer
		}

		if publishDate, ok := result["publishDate"].(string); ok {
			processedResult["publishDate"] = publishDate
		}

		if category, ok := result["category"].(string); ok {
			processedResult["category"] = category
		}

		processedResults = append(processedResults, processedResult)
	}

	respondWithJSON(w, http.StatusOK, processedResults)
}

// Test Jackett Connection Handler
func testJackettConnection(w http.ResponseWriter, r *http.Request) {
	// Add CORS headers
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	// Handle preflight requests
	if r.Method == "OPTIONS" {
		return
	}

	var settings JackettSettings
	if err := json.NewDecoder(r.Body).Decode(&settings); err != nil {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request body"})
		return
	}

	jackettHost := settings.JackettHost
	jackettApiKey := settings.JackettApiKey

	// The UI never sees stored keys, so an empty key means "test with the stored one"
	if jackettApiKey == "" {
		settingsMutex.RLock()
		jackettApiKey = currentSettings.JackettApiKey
		settingsMutex.RUnlock()
	}

	if jackettHost == "" || jackettApiKey == "" {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Jackett host or API key not set"})
		return
	}

	client := createSelectiveProxyClient()
	testURL := fmt.Sprintf("%s/api/v2.0/indexers/all/results?apikey=%s", jackettHost, jackettApiKey)
	req, err := http.NewRequest("GET", testURL, nil)
	if err != nil {
		log.Printf("Error creating request: %v", err)
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("Error making request to Jackett: %v", err)
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to connect to Jackett: " + err.Error()})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		respondWithJSON(w, resp.StatusCode, map[string]string{"error": fmt.Sprintf("Jackett returned status %d", resp.StatusCode)})
		return
	}
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Printf("Error reading response: %v", err)
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to read Jackett response"})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(responseBody)
}

// Search from Jackett
func searchFromJackett(w http.ResponseWriter, r *http.Request) {
	// Add CORS headers
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")

	// Handle preflight requests
	if r.Method == "OPTIONS" {
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	query := r.URL.Query().Get("q")
	if query == "" {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "No search query provided"})
		return
	}

	// search movies in jackett
	settingsMutex.RLock()
	jackettHost := currentSettings.JackettHost
	jackettApiKey := currentSettings.JackettApiKey
	settingsMutex.RUnlock()

	if jackettHost == "" || jackettApiKey == "" {
		http.Error(w, "Jackett host or API key not set", http.StatusBadRequest)
		return
	}

	// Use the client that bypasses proxy for Jackett
	client := createSelectiveProxyClient()

	// Jackett search endpoint - looking for movie torrents
	searchURL := fmt.Sprintf("%s/api/v2.0/indexers/all/results?Query=%s&apikey=%s", jackettHost, url.QueryEscape(query), jackettApiKey)

	req, err := http.NewRequest("GET", searchURL, nil)
	if err != nil {
		log.Printf("Error creating request: %v", err)
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	resp, err := client.Do(req)
	if err != nil {
		log.Printf("Error making request to Jackett: %v", err)
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to connect to Jackett: " + err.Error()})
		return
	}
	defer resp.Body.Close()

	// Read the response body
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Printf("Error reading response: %v", err)
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to read Jackett response"})
		return
	}

	if resp.StatusCode != http.StatusOK {
		respondWithJSON(w, resp.StatusCode, map[string]string{"error": fmt.Sprintf("Jackett returned status %d: %s", resp.StatusCode, string(body))})
		return
	}

	var jacketResponse struct {
		Results []map[string]interface{} `json:"Results"`
	}

	// Parse the JSON response and process the results
	if err := json.Unmarshal(body, &jacketResponse); err != nil {
		log.Printf("Error parsing JSON: %v", err)
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to parse Jackett response"})
		return
	}

	// Process the results to make them more usable by the frontend
	var processedResults []map[string]interface{}
	for _, result := range jacketResponse.Results {
		// Get title and download URL
		title, hasTitle := result["Title"].(string)
		downloadUrl, hasDownloadUrl := result["Link"].(string)

		// Magnet URL might be present in some results
		magnetUrl, hasMagnet := result["MagnetUri"].(string)

		if !hasTitle || title == "" {
			// Skip results without titles
			continue
		}

		// We need at least one of download URL or magnet URL
		if (!hasDownloadUrl || downloadUrl == "") && (!hasMagnet || magnetUrl == "") {
			continue
		}

		// Create a simplified result object with just what we need
		processedResult := map[string]interface{}{
			"title": title,
		}

		// Prefer magnet URLs if available directly
		if hasMagnet && magnetUrl != "" && strings.HasPrefix(magnetUrl, "magnet:") {
			processedResult["magnetUrl"] = magnetUrl
			processedResult["directMagnet"] = true
		} else if hasDownloadUrl && downloadUrl != "" {
			processedResult["downloadUrl"] = downloadUrl
			processedResult["directMagnet"] = false
		}

		// Include optional fields if they exist
		if size, ok := result["Size"].(float64); ok {
			processedResult["size"] = formatSize(size)
		}

		if seeders, ok := result["Seeders"].(float64); ok {
			processedResult["seeders"] = seeders
		}

		if leechers, ok := result["Peers"].(float64); ok {
			processedResult["leechers"] = leechers
		}

		if indexer, ok := result["Tracker"].(string); ok {
			processedResult["indexer"] = indexer
		}

		if publishDate, ok := result["PublishDate"].(string); ok {
			processedResult["publishDate"] = publishDate
		}

		if category, ok := result["category"].(string); ok {
			processedResult["category"] = category
		}

		processedResults = append(processedResults, processedResult)
	}

	respondWithJSON(w, http.StatusOK, processedResults)
}

// Test Proxy Connection Handler
func testProxyConnection(w http.ResponseWriter, r *http.Request) {
	// Add CORS headers
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")

	// Handle preflight requests
	if r.Method == "OPTIONS" {
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var settings ProxySettings
	if err := json.NewDecoder(r.Body).Decode(&settings); err != nil {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request body"})
		return
	}

	proxyURL := settings.ProxyURL

	if proxyURL == "" {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Proxy URL not set"})
		return
	}

	// Parse the proxy URL
	parsedProxyURL, err := url.Parse(proxyURL)
	if err != nil {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid proxy URL: " + err.Error()})
		return
	}

	// Create a transport that uses the proxy
	transport := &http.Transport{
		Proxy: http.ProxyURL(parsedProxyURL),
	}

	// Create client with custom transport and timeout
	client := &http.Client{
		Transport: transport,
		Timeout:   10 * time.Second, // Adjust timeout as needed
	}

	testURL := "https://httpbin.org/ip"
	req, err := http.NewRequest("GET", testURL, nil)
	if err != nil {
		log.Printf("Error creating request: %v", err)
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	resp, err := client.Do(req)
	if err != nil {
		log.Printf("Error making request through proxy: %v", err)
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Proxy connection failed: " + err.Error()})
		return
	}
	defer resp.Body.Close()

	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Printf("Error reading response: %v", err)
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to read proxy response"})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(responseBody)
}

// Helper function to save settings to file (assumes mutex is already locked)
func saveSettingsToFile() error {
	// Create the directory if it doesn't exist
	if err := os.MkdirAll(dataPath("config"), 0755); err != nil {
		log.Fatalf("Failed to create config directory: %v", err)
	}

	settingsMutex.RLock()
	snapshot := currentSettings
	settingsMutex.RUnlock()

	// 0600: the file contains API keys
	file, err := os.OpenFile(settingsFile(), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	// the mode above only applies on creation
	if err := file.Chmod(0600); err != nil {
		log.Printf("Warning: could not chmod settings.json: %v", err)
	}

	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(snapshot); err != nil {
		return err
	}

	return nil
}

// Proxy Settings Save Handler
func saveProxySettingsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	if r.Method == "OPTIONS" {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var newSettings ProxySettings
	if err := json.NewDecoder(r.Body).Decode(&newSettings); err != nil {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request body"})
		return
	}

	settingsMutex.Lock()
	currentSettings.EnableProxy = newSettings.EnableProxy
	currentSettings.ProxyURL = newSettings.ProxyURL
	settingsMutex.Unlock()

	if err := saveSettingsToFile(); err != nil {
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to save settings: " + err.Error()})
		return
	}
	println("Proxy settings saved successfully")

	setGlobalProxy()

	// The shared torrent client dials with the old proxy config; rebuild it
	// so metadata fetches use the new network settings.
	rebuildTorrentClient()

	respondWithJSON(w, http.StatusOK, map[string]string{"message": "Proxy settings saved successfully"})
}

// Prowlarr Settings Save Handler
func saveProwlarrSettingsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	if r.Method == "OPTIONS" {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var newSettings ProwlarrSettings
	if err := json.NewDecoder(r.Body).Decode(&newSettings); err != nil {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request body"})
		return
	}

	settingsMutex.Lock()
	currentSettings.EnableProwlarr = newSettings.EnableProwlarr
	currentSettings.ProwlarrHost = newSettings.ProwlarrHost
	// Empty key means "keep the stored one" (the UI never sees the real key)
	if newSettings.ProwlarrApiKey != "" {
		currentSettings.ProwlarrApiKey = newSettings.ProwlarrApiKey
	}
	currentSettings.SearchTimeoutSeconds = newSettings.SearchTimeoutSeconds
	currentSettings.SkipTLSVerify = newSettings.SkipTLSVerify
	settingsMutex.Unlock()

	if err := saveSettingsToFile(); err != nil {
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to save settings: " + err.Error()})
		return
	}

	respondWithJSON(w, http.StatusOK, map[string]string{"message": "Prowlarr settings saved successfully"})
}

// Jackett Settings Save Handler
func saveJackettSettingsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	if r.Method == "OPTIONS" {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var newSettings JackettSettings
	if err := json.NewDecoder(r.Body).Decode(&newSettings); err != nil {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request body"})
		return
	}

	settingsMutex.Lock()
	currentSettings.EnableJackett = newSettings.EnableJackett
	currentSettings.JackettHost = newSettings.JackettHost
	// Empty key means "keep the stored one" (the UI never sees the real key)
	if newSettings.JackettApiKey != "" {
		currentSettings.JackettApiKey = newSettings.JackettApiKey
	}
	currentSettings.SearchTimeoutSeconds = newSettings.SearchTimeoutSeconds
	currentSettings.SkipTLSVerify = newSettings.SkipTLSVerify
	settingsMutex.Unlock()

	if err := saveSettingsToFile(); err != nil {
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to save settings: " + err.Error()})
		return
	}

	respondWithJSON(w, http.StatusOK, map[string]string{"message": "Jackett settings saved successfully"})
}

// Convert Torrent to Magnet Handler
func convertTorrentToMagnetHandler(w http.ResponseWriter, r *http.Request) {
	// Set CORS headers
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")

	if r.Method == "OPTIONS" {
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Parse multipart form with 10MB memory limit
	const maxUploadSize = 10 << 20 // 10MB
	if err := r.ParseMultipartForm(maxUploadSize); err != nil {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Failed to parse form: " + err.Error()})
		return
	}

	// Get the torrent file from the form data
	file, header, err := r.FormFile("torrent")
	if err != nil {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Missing torrent file"})
		return
	}
	defer file.Close()

	// Check file size
	if header.Size > maxUploadSize {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "File too large"})
		return
	}

	// Read the torrent file content
	fileBytes, err := io.ReadAll(file)
	if err != nil {
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to read file"})
		return
	}

	// Parse torrent file
	mi, err := metainfo.Load(bytes.NewReader(fileBytes))
	if err != nil {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid torrent file: " + err.Error()})
		return
	}

	// Get info hash
	infoHash := mi.HashInfoBytes().String()

	// Build magnet URL components
	magnet := fmt.Sprintf("magnet:?xt=urn:btih:%s", infoHash)

	// Add display name
	info, err := mi.UnmarshalInfo()
	if err == nil {
		magnet += fmt.Sprintf("&dn=%s", url.QueryEscape(info.Name))
	}

	// Add trackers
	for _, tier := range mi.AnnounceList {
		for _, tracker := range tier {
			magnet += fmt.Sprintf("&tr=%s", url.QueryEscape(tracker))
		}
	}

	respondWithJSON(w, http.StatusOK, map[string]string{
		"magnet": magnet,
	})
}
