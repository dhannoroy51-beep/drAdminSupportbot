
package main

import (
	"bytes"
	"encoding/json"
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

// ==========================================
// CONFIGURATION
// ==========================================

const DATA_FILE = "support_data.json"

const WELCOME_MESSAGE = `👋 Welcome to ⒹⓇ ADMIN!

স্বাগতম আমাদের Official Support Center-এ।

আপনার যেকোনো সমস্যা, অভিযোগ অথবা সহযোগিতার জন্য আমরা এখানে আছি।

💬 HOW CAN WE HELP YOU?

নিচের যেকোনো বিষয় আমাদের জানাতে পারেন:

• Account সংক্রান্ত সমস্যা
• Payment ও Transaction সমস্যা
• Technical Issue
• অন্যান্য যেকোনো প্রশ্ন বা অভিযোগ

📩 HOW TO CONTACT US?

আপনার সমস্যাটি বিস্তারিত লিখে অথবা ছবি, ভিডিও ও প্রয়োজনীয় Documents সহ এই Bot-এ পাঠিয়ে দিন।

আমাদের Admin আপনার মেসেজটি পর্যালোচনা করে সরাসরি আপনাকে Reply দেবেন।

🛡 YOUR SUPPORT MATTERS TO US!

আপনার সহযোগিতা ও ধৈর্যের জন্য ধন্যবাদ।

আমরা যথাসাধ্য দ্রুত আপনাকে সাহায্য করার চেষ্টা করব।

— Best Regards,
ⒹⓇ ADMIN`

// ==========================================
// TELEGRAM STRUCTURES
// ==========================================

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
	MessageID     int64    `json:"message_id"`
	Chat          Chat     `json:"chat"`
	From          *User    `json:"from"`
	Text          string   `json:"text"`
	Caption       string   `json:"caption"`
	ReplyToMessage *Message `json:"reply_to_message"`
}

type Update struct {
	UpdateID int64    `json:"update_id"`
	Message  *Message `json:"message"`
}

type APIResponse struct {
	OK          bool            `json:"ok"`
	Description string          `json:"description"`
	Result      json.RawMessage `json:"result"`
}

type ForwardResult struct {
	MessageID int64 `json:"message_id"`
}

// ==========================================
// DATABASE STRUCTURES
// ==========================================

type UserRecord struct {
	ChatID    int64  `json:"chat_id"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
	JoinedAt  int64  `json:"joined_at"`
	LastSeen  int64  `json:"last_seen"`
}

type Database struct {
	Users    map[string]UserRecord `json:"users"`
	Banned   map[string]bool       `json:"banned"`
	ReplyMap map[string]int64      `json:"reply_map"`
}

// ==========================================
// BOT STRUCTURE
// ==========================================

type Bot struct {
	Token   string
	AdminID int64

	Client *http.Client

	DB Database
	Mu sync.Mutex
}

// ==========================================
// DATABASE FUNCTIONS
// ==========================================

func (b *Bot) loadDatabase() {
	data, err := os.ReadFile(DATA_FILE)

	if err == nil {
		if err := json.Unmarshal(data, &b.DB); err != nil {
			log.Printf("Database error: %v", err)
		}
	} else if !os.IsNotExist(err) {
		log.Printf("Database read error: %v", err)
	}

	if b.DB.Users == nil {
		b.DB.Users = make(map[string]UserRecord)
	}

	if b.DB.Banned == nil {
		b.DB.Banned = make(map[string]bool)
	}

	if b.DB.ReplyMap == nil {
		b.DB.ReplyMap = make(map[string]int64)
	}

	b.Mu.Lock()
	err = b.saveDatabaseLocked()
	b.Mu.Unlock()

	if err != nil {
		log.Printf("Database initialization error: %v", err)
	}
}

func (b *Bot) saveDatabaseLocked() error {
	data, err := json.MarshalIndent(b.DB, "", "  ")
	if err != nil {
		return err
	}

	temp := DATA_FILE + ".tmp"

	if err := os.WriteFile(temp, data, 0600); err != nil {
		return err
	}

	return os.Rename(temp, DATA_FILE)
}

func NewBot(token string, adminID int64) *Bot {
	b := &Bot{
		Token:   token,
		AdminID: adminID,

		Client: &http.Client{
			Timeout: 45 * time.Second,
		},
	}

	b.loadDatabase()

	return b
}

// ==========================================
// TELEGRAM API
// ==========================================

func (b *Bot) call(method string, payload any, result any) error {
	apiURL := fmt.Sprintf(
		"https://api.telegram.org/bot%s/%s",
		b.Token,
		method,
	)

	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	req, err := http.NewRequest(
		http.MethodPost,
		apiURL,
		bytes.NewReader(data),
	)
	if err != nil {
		return err
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := b.Client.Do(req)
	if err != nil {
		return err
	}

	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}

	var api APIResponse

	if err := json.Unmarshal(body, &api); err != nil {
		return err
	}

	if resp.StatusCode != http.StatusOK || !api.OK {
		return fmt.Errorf(
			"Telegram API error: %s",
			api.Description,
		)
	}

	if result != nil {
		return json.Unmarshal(api.Result, result)
	}

	return nil
}

// ==========================================
// MESSAGE FUNCTIONS
// ==========================================

func (b *Bot) sendMessage(chatID int64, message string) error {
	return b.call("sendMessage", map[string]any{
		"chat_id": chatID,
		"text":    message,
	}, nil)
}

// ==========================================
// USER MANAGEMENT
// ==========================================

func (b *Bot) registerUser(msg *Message) {
	if msg.From == nil {
		return
	}

	b.Mu.Lock()
	defer b.Mu.Unlock()

	key := strconv.FormatInt(msg.Chat.ID, 10)

	old, exists := b.DB.Users[key]

	joinedAt := time.Now().Unix()

	if exists {
		joinedAt = old.JoinedAt
	}

	b.DB.Users[key] = UserRecord{
		ChatID:    msg.Chat.ID,
		FirstName: msg.From.FirstName,
		LastName:  msg.From.LastName,
		Username:  msg.From.Username,
		JoinedAt:  joinedAt,
		LastSeen:  time.Now().Unix(),
	}

	if err := b.saveDatabaseLocked(); err != nil {
		log.Printf("User save error: %v", err)
	}
}

func (b *Bot) isBanned(userID int64) bool {
	b.Mu.Lock()
	defer b.Mu.Unlock()

	return b.DB.Banned[strconv.FormatInt(userID, 10)]
}

func (b *Bot) banUser(userID int64) error {
	b.Mu.Lock()
	defer b.Mu.Unlock()

	key := strconv.FormatInt(userID, 10)

	b.DB.Banned[key] = true

	return b.saveDatabaseLocked()
}

func (b *Bot) unbanUser(userID int64) error {
	b.Mu.Lock()
	defer b.Mu.Unlock()

	key := strconv.FormatInt(userID, 10)

	delete(b.DB.Banned, key)

	return b.saveDatabaseLocked()
}

// ==========================================
// FORWARD USER MESSAGE TO ADMIN
// ==========================================

func (b *Bot) forwardToAdmin(msg *Message) error {
	var result ForwardResult

	err := b.call("forwardMessage", map[string]any{
		"chat_id":      b.AdminID,
		"from_chat_id": msg.Chat.ID,
		"message_id":   msg.MessageID,
	}, &result)

	if err != nil {
		return err
	}

	b.Mu.Lock()
	defer b.Mu.Unlock()

	key := strconv.FormatInt(result.MessageID, 10)

	b.DB.ReplyMap[key] = msg.Chat.ID

	if err := b.saveDatabaseLocked(); err != nil {
		log.Printf("Reply mapping save error: %v", err)
		return err
	}

	return nil
}

// ==========================================
// ADMIN REPLY TO USER
// ==========================================

func (b *Bot) sendAdminReply(msg *Message) {
	if msg.ReplyToMessage == nil {
		return
	}

	key := strconv.FormatInt(
		msg.ReplyToMessage.MessageID,
		10,
	)

	b.Mu.Lock()
	userID, exists := b.DB.ReplyMap[key]
	b.Mu.Unlock()

	if !exists {
		b.sendMessage(
			b.AdminID,
			"⚠️ Original User পাওয়া যায়নি।\n"+
				"দয়া করে User-এর Forwarded Message-এ Reply করুন।",
		)
		return
	}

	err := b.call("copyMessage", map[string]any{
		"chat_id":      userID,
		"from_chat_id": b.AdminID,
		"message_id":   msg.MessageID,
	}, nil)

	if err != nil {
		log.Printf("Admin reply error: %v", err)

		b.sendMessage(
			b.AdminID,
			"❌ Reply পাঠানো যায়নি।\n"+
				"সম্ভবত User Bot-কে Block করেছেন।",
		)
		return
	}

	log.Printf("Admin reply sent to User: %d", userID)
}

// ==========================================
// ADMIN /BAN /UNBAN /USERS
// ==========================================

func (b *Bot) handleAdminCommand(msg *Message) bool {
	if msg.Text == "" {
		return false
	}

	parts := strings.Fields(msg.Text)

	if len(parts) == 0 {
		return false
	}

	command := strings.Split(parts[0], "@")[0]

	switch command {

	case "/ban":

		if len(parts) != 2 {
			b.sendMessage(
				b.AdminID,
				"Usage:\n/ban 12345678",
			)
			return true
		}

		id, err := strconv.ParseInt(parts[1], 10, 64)

		if err != nil || id <= 0 || id == b.AdminID {
			b.sendMessage(b.AdminID, "❌ Invalid User ID.")
			return true
		}

		if err := b.banUser(id); err != nil {
			b.sendMessage(b.AdminID, "❌ Ban failed.")
			return true
		}

		b.sendMessage(
			b.AdminID,
			fmt.Sprintf(
				"🚫 User %d successfully banned.",
				id,
			),
		)

		return true

	case "/unban":

		if len(parts) != 2 {
			b.sendMessage(
				b.AdminID,
				"Usage:\n/unban 12345678",
			)
			return true
		}

		id, err := strconv.ParseInt(parts[1], 10, 64)

		if err != nil || id <= 0 {
			b.sendMessage(b.AdminID, "❌ Invalid User ID.")
			return true
		}

		if err := b.unbanUser(id); err != nil {
			b.sendMessage(b.AdminID, "❌ Unban failed.")
			return true
		}

		b.sendMessage(
			b.AdminID,
			fmt.Sprintf(
				"✅ User %d successfully unbanned.",
				id,
			),
		)

		return true

	case "/users":

		page := 1

		if len(parts) > 1 {
			p, err := strconv.Atoi(parts[1])

			if err != nil || p < 1 {
				b.sendMessage(b.AdminID, "Usage: /users [page]")
				return true
			}

			page = p
		}

		b.showUsers(page)
		return true

	case "/help":

		b.sendMessage(
			b.AdminID,
			"ⒹⓇ ADMIN PANEL\n\n"+
				"/ban USER_ID - Ban User\n"+
				"/unban USER_ID - Unban User\n"+
				"/users - User List\n"+
				"/users 2 - Next Page\n"+
				"/help - Admin Commands",
		)

		return true
	}

	return false
}

// ==========================================
// SHOW USERS WITH PAGINATION
// ==========================================

func (b *Bot) showUsers(page int) {
	b.Mu.Lock()

	users := make([]UserRecord, 0, len(b.DB.Users))

	for _, u := range b.DB.Users {
		users = append(users, u)
	}

	bannedCount := len(b.DB.Banned)

	banned := make(map[string]bool, len(b.DB.Banned))

	for k, v := range b.DB.Banned {
		banned[k] = v
	}

	b.Mu.Unlock()

	sort.Slice(users, func(i, j int) bool {
		return users[i].LastSeen > users[j].LastSeen
	})

	total := len(users)
	perPage := 10

	totalPages := (total + perPage - 1) / perPage

	if totalPages == 0 {
		totalPages = 1
	}

	if page > totalPages {
		b.sendMessage(b.AdminID, "❌ এই Page-এ কোনো User নেই।")
		return
	}

	start := (page - 1) * perPage
	end := start + perPage

	if end > total {
		end = total
	}

	var out strings.Builder

	fmt.Fprintf(
		&out,
		"👥 ⒹⓇ ADMIN - USER PANEL\n\n"+
			"Total Users: %d\n"+
			"Banned Users: %d\n"+
			"Page: %d/%d\n\n",
		total,
		bannedCount,
		page,
		totalPages,
	)

	for i := start; i < end; i++ {
		u := users[i]

		name := strings.TrimSpace(u.FirstName + " " + u.LastName)

		if name == "" {
			name = "Unknown"
		}

		username := "N/A"

		if u.Username != "" {
			username = "@" + u.Username
		}

		status := "🟢 Active"

		if banned[strconv.FormatInt(u.ChatID, 10)] {
			status = "🔴 Banned"
		}

		fmt.Fprintf(
			&out,
			"%d. %s\nID: %d\nUsername: %s\nStatus: %s\n\n",
			i+1,
			name,
			u.ChatID,
			username,
			status,
		)
	}

	if page < totalPages {
		fmt.Fprintf(
			&out,
			"Next Page: /users %d",
			page+1,
		)
	}

	b.sendMessage(b.AdminID, out.String())
}

// ==========================================
// UPDATE HANDLER
// ==========================================

func (b *Bot) handleUpdate(update Update) {
	msg := update.Message

	if msg == nil {
		return
	}

	// ADMIN MESSAGE
	if msg.Chat.ID == b.AdminID {

		if b.handleAdminCommand(msg) {
			return
		}

		b.sendAdminReply(msg)
		return
	}

	// PRIVATE USER ONLY
	if msg.Chat.Type != "private" {
		return
	}

	// REGISTER USER
	b.registerUser(msg)

	// BAN CHECK
	if b.isBanned(msg.Chat.ID) {
		b.sendMessage(
			msg.Chat.ID,
			"🚫 দুঃখিত! আপনার Support ব্যবহারের অনুমতি বন্ধ করা হয়েছে।",
		)
		return
	}

	// START COMMAND
	if msg.Text == "/start" ||
		strings.HasPrefix(msg.Text, "/start ") {

		b.sendMessage(msg.Chat.ID, WELCOME_MESSAGE)
		return
	}

	// FORWARD ALL SUPPORTED MESSAGES
	err := b.forwardToAdmin(msg)

	if err != nil {
		log.Printf("Forward error: %v", err)

		b.sendMessage(
			msg.Chat.ID,
			"❌ আপনার মেসেজ পাঠানো যায়নি।\n"+
				"দয়া করে আবার চেষ্টা করুন।",
		)
		return
	}

	b.sendMessage(
		msg.Chat.ID,
		"✅ আপনার মেসেজ Admin-এর কাছে পৌঁছে গেছে।\n\n"+
			"আমাদের Admin শীঘ্রই আপনাকে Reply দেবেন।",
	)

	log.Printf("New support message from %d", msg.Chat.ID)
}

// ==========================================
// TELEGRAM LONG POLLING
// ==========================================

func (b *Bot) StartPolling() {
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
			log.Printf("Polling error: %v", err)
			time.Sleep(3 * time.Second)
			continue
		}

		for _, update := range updates {

			if update.UpdateID >= offset {
				offset = update.UpdateID + 1
			}

			b.handleUpdate(update)
		}
	}
}

// ==========================================
// HTTP WEB SERVICE
// ==========================================

func StartWebServer() {
	mux := http.NewServeMux()

	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {

		if r.Method != http.MethodGet {
			http.Error(
				w,
				"Method Not Allowed",
				http.StatusMethodNotAllowed,
			)
			return
		}

		w.Header().Set(
			"Content-Type",
			"application/json",
		)

		w.WriteHeader(http.StatusOK)

		fmt.Fprint(
			w,
			`{"status":"online","service":"DR Support Bot"}`,
		)
	})

	port := os.Getenv("PORT")

	if port == "" {
		port = "8080"
	}

	server := &http.Server{
		Addr:              ":" + port,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	log.Printf("Web Service Running on Port %s", port)

	if err := server.ListenAndServe(); err != nil &&
		err != http.ErrServerClosed {

		log.Printf("Web Server Error: %v", err)
	}
}

// ==========================================
// MAIN
// ==========================================

func main() {
	token := os.Getenv("BOT_TOKEN")
	adminString := os.Getenv("ADMIN_ID")

	if token == "" || adminString == "" {
		log.Fatal("BOT_TOKEN and ADMIN_ID are required")
	}

	adminID, err := strconv.ParseInt(adminString, 10, 64)

	if err != nil || adminID <= 0 {
		log.Fatal("Invalid ADMIN_ID")
	}

	bot := NewBot(token, adminID)

	// Remove existing Webhook
	err = bot.call("deleteWebhook", map[string]any{
		"drop_pending_updates": false,
	}, nil)

	if err != nil {
		log.Fatal("Webhook removal failed: ", err)
	}

	// Start Web Service
	go StartWebServer()

	// Start Telegram Polling
	bot.StartPolling()
}
