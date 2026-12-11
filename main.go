package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const dataFile = "support_data.json"

const welcomeMessage = `👋 Welcome to ⒹⓇ ADMIN!

স্বাগতম আমাদের Official Support Center-এ।

আপনার যেকোনো সমস্যা, অভিযোগ অথবা সহযোগিতার জন্য আমরা এখানে আছি।

💬 HOW CAN WE HELP YOU?

নিচের যেকোনো বিষয় আমাদের জানাতে পারেন:
• Account সংক্রান্ত সমস্যা
• Payment ও Transaction সমস্যা
• Technical Issue
• অন্যান্য যেকোনো প্রশ্ন বা অভিযোগ

📩 HOW TO CONTACT US?

আপনার সমস্যাটি বিস্তারিত লিখে অথবা ছবি, ভিডিও, Voice, Document সহ এই Bot-এ পাঠিয়ে দিন।

আমাদের Admin আপনার মেসেজটি পর্যালোচনা করে সরাসরি আপনাকে Reply দেবেন।

🛡 YOUR SUPPORT MATTERS TO US!

আপনার সহযোগিতা ও ধৈর্যের জন্য ধন্যবাদ। আমরা যথাসাধ্য দ্রুত আপনাকে সাহায্য করার চেষ্টা করব।

— Best Regards,
ⒹⓇ ADMIN`

type Chat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

type User struct {
	ID        int64  `json:"id"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
}

type Message struct {
	MessageID      int64    `json:"message_id"`
	Chat           Chat     `json:"chat"`
	From           *User    `json:"from"`
	Text           string   `json:"text"`
	ReplyToMessage *Message `json:"reply_to_message"`
}

type Update struct {
	UpdateID int64    `json:"update_id"`
	Message  *Message `json:"message"`
}

type apiResponse struct {
	OK          bool            `json:"ok"`
	Description string          `json:"description"`
	Result      json.RawMessage `json:"result"`
}

type sentMessage struct {
	MessageID int64 `json:"message_id"`
}

type userRecord struct {
	ChatID    int64  `json:"chat_id"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
	JoinedAt  int64  `json:"joined_at"`
	LastSeen  int64  `json:"last_seen"`
}

type database struct {
	Users    map[string]userRecord `json:"users"`
	Banned   map[string]bool       `json:"banned"`
	ReplyMap map[string]int64      `json:"reply_map"`
}

type Bot struct {
	token   string
	adminID int64
	client  *http.Client

	mu sync.Mutex
	db database
}

func newBot(token string, adminID int64) (*Bot, error) {
	b := &Bot{
		token:   token,
		adminID: adminID,
		client: &http.Client{
			Timeout: 40 * time.Second, // Telegram long poll timeout is 30 seconds.
		},
		db: database{
			Users:    make(map[string]userRecord),
			Banned:   make(map[string]bool),
			ReplyMap: make(map[string]int64),
		},
	}

	if err := b.loadDatabase(); err != nil {
		return nil, err
	}
	return b, nil
}

func (b *Bot) loadDatabase() error {
	data, err := os.ReadFile(dataFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read %s: %w", dataFile, err)
	}
	if err == nil {
		if err := json.Unmarshal(data, &b.db); err != nil {
			return fmt.Errorf("parse %s: %w (fix or back up the file; it was not overwritten)", dataFile, err)
		}
	}

	if b.db.Users == nil {
		b.db.Users = make(map[string]userRecord)
	}
	if b.db.Banned == nil {
		b.db.Banned = make(map[string]bool)
	}
	if b.db.ReplyMap == nil {
		b.db.ReplyMap = make(map[string]int64)
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	return b.saveDatabaseLocked()
}

// saveDatabaseLocked must only be called while b.mu is held.
func (b *Bot) saveDatabaseLocked() error {
	data, err := json.MarshalIndent(b.db, "", "  ")
	if err != nil {
		return err
	}

	tmp := dataFile + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, dataFile); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (b *Bot) call(method string, payload any, result any) error {
	endpoint := fmt.Sprintf("https://api.telegram.org/bot%s/%s", b.token, method)
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode %s request: %w", method, err)
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create %s request: %w", method, err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := b.client.Do(req)
	if err != nil {
		return fmt.Errorf("call %s: %w", method, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read %s response: %w", method, err)
	}

	var api apiResponse
	if err := json.Unmarshal(respBody, &api); err != nil {
		return fmt.Errorf("decode %s response (HTTP %d): %w", method, resp.StatusCode, err)
	}
	if resp.StatusCode != http.StatusOK || !api.OK {
		return fmt.Errorf("Telegram %s failed (HTTP %d): %s", method, resp.StatusCode, api.Description)
	}
	if result != nil && len(api.Result) > 0 {
		if err := json.Unmarshal(api.Result, result); err != nil {
			return fmt.Errorf("decode %s result: %w", method, err)
		}
	}
	return nil
}

func (b *Bot) sendMessage(chatID int64, text string) error {
	err := b.call("sendMessage", map[string]any{
		"chat_id": chatID,
		"text":    text,
	}, nil)
	if err != nil {
		log.Printf("SEND MESSAGE FAILED | chat_id=%d | %v", chatID, err)
		return err
	}
	log.Printf("MESSAGE SENT | chat_id=%d", chatID)
	return nil
}

func (b *Bot) registerUser(msg *Message) error {
	if msg.From == nil {
		return nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	key := strconv.FormatInt(msg.Chat.ID, 10)
	old, exists := b.db.Users[key]
	joinedAt := time.Now().Unix()
	if exists && old.JoinedAt != 0 {
		joinedAt = old.JoinedAt
	}

	b.db.Users[key] = userRecord{
		ChatID:    msg.Chat.ID,
		FirstName: msg.From.FirstName,
		LastName:  msg.From.LastName,
		Username:  msg.From.Username,
		JoinedAt:  joinedAt,
		LastSeen:  time.Now().Unix(),
	}
	return b.saveDatabaseLocked()
}

func (b *Bot) isBanned(userID int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.db.Banned[strconv.FormatInt(userID, 10)]
}

func (b *Bot) setBan(userID int64, banned bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	key := strconv.FormatInt(userID, 10)
	if banned {
		b.db.Banned[key] = true
	} else {
		delete(b.db.Banned, key)
	}
	return b.saveDatabaseLocked()
}

func (b *Bot) forwardToAdmin(msg *Message) error {
	var forwarded sentMessage
	err := b.call("forwardMessage", map[string]any{
		"chat_id":      b.adminID,
		"from_chat_id": msg.Chat.ID,
		"message_id":   msg.MessageID,
	}, &forwarded)
	if err != nil {
		return err
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	b.db.ReplyMap[strconv.FormatInt(forwarded.MessageID, 10)] = msg.Chat.ID
	if err := b.saveDatabaseLocked(); err != nil {
		return fmt.Errorf("message forwarded but reply mapping could not be saved: %w", err)
	}
	return nil
}

func (b *Bot) sendAdminReply(msg *Message) {
	if msg.ReplyToMessage == nil {
		return
	}

	key := strconv.FormatInt(msg.ReplyToMessage.MessageID, 10)
	b.mu.Lock()
	userID, exists := b.db.ReplyMap[key]
	b.mu.Unlock()
	if !exists {
		_ = b.sendMessage(b.adminID, "⚠️ এই মেসেজের User Mapping পাওয়া যায়নি। Admin-এর কাছে আসা মূল Forwarded Message-এ সরাসরি Reply করুন।")
		return
	}

	// copyMessage supports text and most Telegram media types while hiding the admin's account identity.
	err := b.call("copyMessage", map[string]any{
		"chat_id":      userID,
		"from_chat_id": b.adminID,
		"message_id":   msg.MessageID,
	}, nil)
	if err != nil {
		log.Printf("ADMIN REPLY FAILED | user_id=%d | %v", userID, err)
		_ = b.sendMessage(b.adminID, fmt.Sprintf("❌ User %d-কে Reply পাঠানো যায়নি: %v", userID, err))
		return
	}
	log.Printf("ADMIN REPLY DELIVERED | user_id=%d", userID)
}

func parseCommand(text string) (string, []string) {
	fields := strings.Fields(text)
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "/") {
		return "", nil
	}
	command := strings.SplitN(fields[0], "@", 2)[0]
	return strings.ToLower(command), fields[1:]
}

func (b *Bot) handleAdminCommand(msg *Message) bool {
	command, args := parseCommand(msg.Text)
	if command == "" {
		return false
	}

	switch command {
	case "/help":
		_ = b.sendMessage(b.adminID, "ⒹⓇ ADMIN PANEL\n\n/ban USER_ID — Ban user\n/unban USER_ID — Unban user\n/users — User list\n/users 2 — User list page 2\n/help — Show commands")
		return true

	case "/ban", "/unban":
		if len(args) != 1 {
			_ = b.sendMessage(b.adminID, "ব্যবহার:\n/ban 12345678\n/unban 12345678")
			return true
		}
		id, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil || id <= 0 || id == b.adminID {
			_ = b.sendMessage(b.adminID, "❌ Invalid User ID. নিজের Admin ID ban করা যাবে না।")
			return true
		}
		ban := command == "/ban"
		if err := b.setBan(id, ban); err != nil {
			_ = b.sendMessage(b.adminID, "❌ Database save failed: "+err.Error())
			return true
		}
		if ban {
			_ = b.sendMessage(b.adminID, fmt.Sprintf("🚫 User %d successfully banned.", id))
		} else {
			_ = b.sendMessage(b.adminID, fmt.Sprintf("✅ User %d successfully unbanned.", id))
		}
		return true

	case "/users":
		page := 1
		if len(args) > 1 {
			_ = b.sendMessage(b.adminID, "ব্যবহার: /users অথবা /users 2")
			return true
		}
		if len(args) == 1 {
			p, err := strconv.Atoi(args[0])
			if err != nil || p < 1 {
				_ = b.sendMessage(b.adminID, "Page number অবশ্যই 1 বা তার বেশি হতে হবে।")
				return true
			}
			page = p
		}
		b.showUsers(page)
		return true
	}

	return false
}

func (b *Bot) showUsers(page int) {
	b.mu.Lock()
	users := make([]userRecord, 0, len(b.db.Users))
	for _, user := range b.db.Users {
		users = append(users, user)
	}
	bannedCount := len(b.db.Banned)
	banned := make(map[string]bool, len(b.db.Banned))
	for key, value := range b.db.Banned {
		banned[key] = value
	}
	b.mu.Unlock()

	sort.Slice(users, func(i, j int) bool { return users[i].LastSeen > users[j].LastSeen })

	const perPage = 10
	total := len(users)
	totalPages := (total + perPage - 1) / perPage
	if totalPages == 0 {
		totalPages = 1
	}
	if page > totalPages {
		_ = b.sendMessage(b.adminID, fmt.Sprintf("❌ এই Page নেই। মোট Page: %d", totalPages))
		return
	}

	start := (page - 1) * perPage
	end := start + perPage
	if end > total {
		end = total
	}

	var out strings.Builder
	fmt.Fprintf(&out, "👥 ⒹⓇ ADMIN — USER PANEL\n\nTotal Users: %d\nBanned Users: %d\nPage: %d/%d\n\n", total, bannedCount, page, totalPages)
	for i := start; i < end; i++ {
		u := users[i]
		name := strings.TrimSpace(u.FirstName + " " + u.LastName)
		if name == "" {
			name = "Unknown"
		}
		if len([]rune(name)) > 60 {
			name = string([]rune(name)[:60]) + "…"
		}
		username := "N/A"
		if u.Username != "" {
			username = "@" + u.Username
		}
		status := "🟢 Active"
		if banned[strconv.FormatInt(u.ChatID, 10)] {
			status = "🔴 Banned"
		}
		fmt.Fprintf(&out, "%d. %s\nID: %d\nUsername: %s\nStatus: %s\n\n", i+1, name, u.ChatID, username, status)
	}
	if page < totalPages {
		fmt.Fprintf(&out, "পরের Page: /users %d", page+1)
	}
	_ = b.sendMessage(b.adminID, out.String())
}

func (b *Bot) handleUpdate(update Update) {
	msg := update.Message
	if msg == nil {
		return
	}

	log.Printf("UPDATE RECEIVED | chat_id=%d | message_id=%d | text=%q", msg.Chat.ID, msg.MessageID, msg.Text)

	// Only the configured admin's private chat can run admin commands or send replies.
	if msg.Chat.ID == b.adminID && msg.Chat.Type == "private" {
		if b.handleAdminCommand(msg) {
			return
		}
		b.sendAdminReply(msg)
		return
	}

	if msg.Chat.Type != "private" {
		return
	}

	if err := b.registerUser(msg); err != nil {
		log.Printf("REGISTER USER FAILED | chat_id=%d | %v", msg.Chat.ID, err)
		_ = b.sendMessage(msg.Chat.ID, "⚠️ আপনার তথ্য সংরক্ষণে সমস্যা হয়েছে। কিছুক্ষণ পর আবার চেষ্টা করুন।")
		return
	}

	if b.isBanned(msg.Chat.ID) {
		_ = b.sendMessage(msg.Chat.ID, "🚫 দুঃখিত! আপনার Support ব্যবহারের অনুমতি বন্ধ করা হয়েছে।")
		return
	}

	command, _ := parseCommand(msg.Text)
	if command == "/start" {
		_ = b.sendMessage(msg.Chat.ID, welcomeMessage)
		return
	}

	if err := b.forwardToAdmin(msg); err != nil {
		log.Printf("FORWARD FAILED | user_id=%d | %v", msg.Chat.ID, err)
		_ = b.sendMessage(msg.Chat.ID, "❌ আপনার মেসেজ Admin-এর কাছে পাঠানো যায়নি। দয়া করে আবার চেষ্টা করুন।")
		return
	}

	_ = b.sendMessage(msg.Chat.ID, "✅ আপনার মেসেজ Admin-এর কাছে পৌঁছে গেছে। আমাদের Admin শীঘ্রই আপনাকে Reply দেবেন।")
}

func (b *Bot) startPolling() {
	var offset int64
	log.Println("Telegram Long Polling Started...")

	for {
		var updates []Update
		err := b.call("getUpdates", map[string]any{
			"offset":          offset,
			"timeout":         30,
			"allowed_updates": []string{"message"},
		}, &updates)
		if err != nil {
			log.Printf("POLLING ERROR: %v", err)
			time.Sleep(3 * time.Second)
			continue
		}

		for _, update := range updates {
			b.handleUpdate(update)
			if update.UpdateID >= offset {
				offset = update.UpdateID + 1
			}
		}
	}
}

func startWebServer() error {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "ⒹⓇ ADMIN Support Bot is running.\n")
	})
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"online","service":"DR Admin Support Bot"}`)
	})

	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = "8080"
	}
	if _, err := strconv.Atoi(port); err != nil {
		return fmt.Errorf("invalid PORT %q", port)
	}

	server := &http.Server{
		Addr:              ":" + port,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("Web Service Running on Port %s", port)
	return server.ListenAndServe()
}

func main() {
	token := strings.TrimSpace(os.Getenv("BOT_TOKEN"))
	adminIDText := strings.TrimSpace(os.Getenv("ADMIN_ID"))
	if token == "" || adminIDText == "" {
		log.Fatal("BOT_TOKEN and ADMIN_ID environment variables are required")
	}

	adminID, err := strconv.ParseInt(adminIDText, 10, 64)
	if err != nil || adminID <= 0 {
		log.Fatal("ADMIN_ID must be a valid positive Telegram user ID")
	}

	bot, err := newBot(token, adminID)
	if err != nil {
		log.Fatalf("Database initialization failed: %v", err)
	}

	// Validate the token and identify the bot before starting polling.
	var botInfo struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
	}
	if err := bot.call("getMe", map[string]any{}, &botInfo); err != nil {
		log.Fatalf("Telegram bot authentication failed: %v", err)
	}
	log.Printf("Authenticated as @%s (bot_id=%d)", botInfo.Username, botInfo.ID)

	// Long polling cannot run while a webhook is configured.
	if err := bot.call("deleteWebhook", map[string]any{
		"drop_pending_updates": false,
	}, nil); err != nil {
		log.Fatalf("Could not remove existing webhook: %v", err)
	}

	go func() {
		if err := startWebServer(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("Web service failed: %v", err)
		}
	}()

	bot.startPolling()
}
