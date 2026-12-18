package main

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "github.com/lib/pq"
	qrcode "github.com/skip2/go-qrcode"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

var nonDigits = regexp.MustCompile(`\D+`)

type bridge struct {
	mu       sync.RWMutex
	client   *whatsmeow.Client
	qrData   string
	lastErr  string
	apiKey   string
	dbURL    string
	starting bool
}

func appendSearchPath(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		return dsn
	}
	q := u.Query()
	q.Set("search_path", "tg_wa,public")
	u.RawQuery = q.Encode()
	return u.String()
}

func (b *bridge) initWhatsApp(ctx context.Context) {
	b.mu.Lock()
	if b.starting {
		b.mu.Unlock()
		return
	}
	b.starting = true
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.starting = false
		b.mu.Unlock()
	}()

	if b.dbURL == "" {
		b.setErr("DATABASE_URL is not configured yet")
		return
	}

	rawDB, err := sql.Open("postgres", b.dbURL)
	if err != nil {
		b.setErr(fmt.Sprintf("postgres open failed: %v", err))
		return
	}
	if _, err := rawDB.ExecContext(ctx, "create schema if not exists tg_wa"); err != nil {
		_ = rawDB.Close()
		b.setErr(fmt.Sprintf("schema init failed: %v", err))
		return
	}
	_ = rawDB.Close()

	storeURL := appendSearchPath(b.dbURL)
	container, err := sqlstore.New(ctx, "postgres", storeURL, waLog.Stdout("DB", "WARN", true))
	if err != nil {
		b.setErr(fmt.Sprintf("sqlstore failed: %v", err))
		return
	}

	verCtx, cancelVer := context.WithTimeout(ctx, 5*time.Second)
	if latestVer, err := whatsmeow.GetLatestVersion(verCtx, nil); err == nil && latestVer != nil {
		store.SetWAVersion(*latestVer)
	}
	cancelVer()

	deviceStore, err := container.GetFirstDevice(ctx)
	if err != nil {
		b.setErr(fmt.Sprintf("get device failed: %v", err))
		return
	}

	client := whatsmeow.NewClient(deviceStore, waLog.Stdout("WA", "INFO", true))
	client.AddEventHandler(func(evt any) {
		switch e := evt.(type) {
		case *events.Connected, *events.PairSuccess:
			b.mu.Lock()
			b.qrData = ""
			b.lastErr = ""
			b.mu.Unlock()
		case *events.ConnectFailure:
			b.setErr(fmt.Sprintf("WhatsApp connect error (%v): %s", e.Reason, e.Message))
		case *events.LoggedOut:
			b.mu.Lock()
			b.qrData = ""
			b.lastErr = "Logged out from WhatsApp. Refresh QR to pair again."
			b.mu.Unlock()
		}
	})

	b.mu.Lock()
	old := b.client
	b.client = client
	b.qrData = ""
	b.lastErr = ""
	b.mu.Unlock()
	if old != nil {
		old.Disconnect()
	}

	if client.Store.ID == nil {
		qrChan, _ := client.GetQRChannel(ctx)
		if err := client.Connect(); err != nil {
			b.setErr(fmt.Sprintf("connect failed: %v", err))
			return
		}
		go func() {
			for evt := range qrChan {
				if evt.Event == "code" {
					png, err := qrcode.Encode(evt.Code, qrcode.Medium, 280)
					if err == nil {
						b.mu.Lock()
						b.qrData = "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
						b.lastErr = ""
						b.mu.Unlock()
					}
				} else if evt.Event == "timeout" {
					b.mu.Lock()
					b.qrData = ""
					b.lastErr = "QR code expired. Click Refresh QR."
					b.mu.Unlock()
				}
			}
		}()
	} else {
		if err := client.Connect(); err != nil {
			b.setErr(fmt.Sprintf("reconnect failed: %v", err))
			return
		}
	}
}

func (b *bridge) setErr(msg string) {
	b.mu.Lock()
	b.lastErr = msg
	b.mu.Unlock()
	log.Println("[wa-bridge]", msg)
}

func (b *bridge) authorize(r *http.Request) bool {
	if b.apiKey == "" {
		return false
	}
	got := r.Header.Get("apikey")
	if got == "" {
		auth := r.Header.Get("Authorization")
		if strings.HasPrefix(auth, "Bearer ") {
			got = strings.TrimPrefix(auth, "Bearer ")
		}
	}
	return len(got) == len(b.apiKey) && subtle.ConstantTimeCompare([]byte(got), []byte(b.apiKey)) == 1
}

func (b *bridge) statusPayload() map[string]any {
	b.mu.RLock()
	client := b.client
	qr := b.qrData
	lastErr := b.lastErr
	b.mu.RUnlock()

	connected := client != nil && client.IsConnected()
	loggedIn := client != nil && client.IsLoggedIn()
	name := ""
	if loggedIn && client.Store != nil {
		name = client.Store.PushName
	}
	if loggedIn {
		qr = ""
	}
	return map[string]any{
		"connected": connected,
		"loggedIn":  loggedIn,
		"name":      name,
		"qr":        qr,
		"error":     lastErr,
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("content-type", "application/json; charset=utf-8")
	w.Header().Set("cache-control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

const pageHTML = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>Touch Grass WhatsApp Bridge</title>
  <style>
    :root { color-scheme: dark; font-family: system-ui, -apple-system, sans-serif; }
    body { margin: 0; min-height: 100vh; display: grid; place-items: center; background: #0f0f12; color: #f2f2f0; padding: 1.5rem; }
    .card { width: 100%; max-width: 26rem; background: #1a1a1f; border: 1px solid #2b2b34; border-radius: 1.25rem; padding: 1.5rem; text-align: center; display: grid; gap: 1rem; }
    h1 { margin: 0; font-size: 1.25rem; }
    p { margin: 0; color: #a1a1aa; font-size: 0.94rem; line-height: 1.45; }
    .qr { background: #fff; padding: 0.75rem; border-radius: 0.9rem; width: 260px; height: 260px; margin: 0 auto; display: grid; place-items: center; }
    .qr img { width: 100%; height: 100%; display: block; }
    .pill { display: inline-block; padding: 0.35rem 0.75rem; border-radius: 999px; font-size: 0.85rem; font-weight: 600; margin: 0 auto; }
    .ok { background: #193827; color: #74e3a2; }
    .wait { background: #262630; color: #d4d4d8; }
    .err { color: #f87171; font-size: 0.88rem; }
    button { border: 0; border-radius: 0.75rem; padding: 0.65rem 1rem; background: #f2f2f0; color: #0f0f12; font-weight: 600; cursor: pointer; }
    button:disabled { opacity: 0.5; cursor: default; }
  </style>
</head>
<body>
  <main class="card">
    <h1>Touch Grass WhatsApp</h1>
    <div id="badge" class="pill wait">Checking status...</div>
    <p id="desc">Wait a moment while the WhatsApp session initializes.</p>
    <div id="qrBox" class="qr" style="display:none"><img id="qrImg" alt="WhatsApp QR code" /></div>
    <p id="err" class="err" style="display:none"></p>
    <button id="refreshBtn" type="button" style="display:none">Refresh QR</button>
  </main>
  <script>
    const badge = document.getElementById("badge");
    const desc = document.getElementById("desc");
    const qrBox = document.getElementById("qrBox");
    const qrImg = document.getElementById("qrImg");
    const errEl = document.getElementById("err");
    const btn = document.getElementById("refreshBtn");

    async function poll() {
      try {
        const res = await fetch("/status", { cache: "no-store" });
        const s = await res.json();
        errEl.style.display = s.error ? "block" : "none";
        errEl.textContent = s.error || "";
        if (s.loggedIn) {
          badge.className = "pill ok";
          badge.textContent = s.connected ? "Connected" : "Reconnecting...";
          desc.textContent = (s.name ? "Linked as " + s.name + ". " : "") + "WhatsApp OTPs and nudges from Touch Grass are ready.";
          qrBox.style.display = "none";
          btn.style.display = "none";
        } else if (s.qr) {
          badge.className = "pill wait";
          badge.textContent = "Scan QR to link WhatsApp";
          desc.textContent = "Open WhatsApp on your phone, tap Linked Devices -> Link a Device, and scan this code.";
          qrImg.src = s.qr;
          qrBox.style.display = "grid";
          btn.style.display = "inline-block";
        } else {
          badge.className = "pill wait";
          badge.textContent = "Waiting for QR...";
          desc.textContent = "Connecting to WhatsApp Web. A QR code will appear shortly.";
          qrBox.style.display = "none";
          btn.style.display = "inline-block";
        }
      } catch {
        errEl.style.display = "block";
        errEl.textContent = "Could not reach bridge server.";
      }
    }

    btn.addEventListener("click", async () => {
      btn.disabled = true;
      await fetch("/reconnect", { method: "POST" }).catch(() => {});
      setTimeout(() => { btn.disabled = false; poll(); }, 800);
    });

    poll();
    setInterval(poll, 2500);
  </script>
</body>
</html>`

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	b := &bridge{
		apiKey: strings.TrimSpace(os.Getenv("GLOBAL_API_KEY")),
		dbURL:  strings.TrimSpace(os.Getenv("DATABASE_URL")),
	}

	rootCtx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	go b.initWhatsApp(rootCtx)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, b.statusPayload())
	})
	mux.HandleFunc("POST /reconnect", func(w http.ResponseWriter, r *http.Request) {
		b.mu.RLock()
		loggedIn := b.client != nil && b.client.IsLoggedIn()
		b.mu.RUnlock()
		if loggedIn {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "alreadyLoggedIn": true})
			return
		}
		go b.initWhatsApp(rootCtx)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && !strings.HasPrefix(r.URL.Path, "/manager") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("content-type", "text/html; charset=utf-8")
		w.Header().Set("cache-control", "no-store")
		_, _ = w.Write([]byte(pageHTML))
	})
	mux.HandleFunc("GET /instance/all", func(w http.ResponseWriter, r *http.Request) {
		if !b.authorize(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		writeJSON(w, http.StatusOK, b.statusPayload())
	})
	mux.HandleFunc("POST /send/text", func(w http.ResponseWriter, r *http.Request) {
		if !b.authorize(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		var req struct {
			Number string `json:"number"`
			Text   string `json:"text"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
		digits := nonDigits.ReplaceAllString(req.Number, "")
		if len(digits) < 7 || strings.TrimSpace(req.Text) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "number and text required"})
			return
		}

		b.mu.RLock()
		client := b.client
		b.mu.RUnlock()
		if client == nil || !client.IsLoggedIn() {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "WhatsApp is not linked yet. Open the bridge page and scan the QR code."})
			return
		}
		if !client.IsConnected() {
			_ = client.Connect()
		}

		checkCtx, cancelCheck := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancelCheck()
		onWA, err := client.IsOnWhatsApp(checkCtx, []string{"+" + digits})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": fmt.Sprintf("whatsapp lookup failed: %v", err)})
			return
		}
		if len(onWA) == 0 || !onWA[0].IsIn {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "This number is not registered on WhatsApp."})
			return
		}

		sendCtx, cancelSend := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancelSend()
		resp, err := client.SendMessage(sendCtx, onWA[0].JID, &waE2E.Message{
			Conversation: proto.String(req.Text),
		})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": fmt.Sprintf("send failed: %v", err)})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": resp.ID})
	})

	srv := &http.Server{Addr: ":" + port, Handler: mux}
	go func() {
		<-rootCtx.Done()
		shutCtx, cancelShut := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelShut()
		_ = srv.Shutdown(shutCtx)
		b.mu.RLock()
		c := b.client
		b.mu.RUnlock()
		if c != nil {
			c.Disconnect()
		}
	}()

	log.Printf("Touch Grass WhatsApp Bridge listening on :%s", port)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
