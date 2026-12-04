package handler

import (
	"net/http"

	"example.com/svc/di"
)

type Store interface{ Create() string }

type ReminderHandler struct{}

func (h *ReminderHandler) Create() string { return "reminder" }

type CampaignHandler struct{}

func (h *CampaignHandler) Create() string { return "campaign" }

type Reminder struct{ ID int64 }

func (Reminder) TableName() string { return "push_reminders" }

const listSQL = "SELECT id, status " +
	"FROM push_reminders WHERE user_id = ?"

const upsertSQL = "INSERT INTO push_stats (d, status) VALUES (?, ?) ON DUPLICATE KEY UPDATE status = VALUES(status)"

func (h *ReminderHandler) List() string { return listSQL }

func (h *ReminderHandler) Save() any { return &Reminder{} }

func Upsert() string { return upsertSQL }

func wrap(f func() string) http.HandlerFunc { return func(http.ResponseWriter, *http.Request) {} }

func Routes(mux *http.ServeMux) {
	r := &ReminderHandler{}
	mux.Handle("POST /api/v1/reminders/create", wrap(r.Create))
}

type chatCtrl struct{}

func (c *chatCtrl) status() {}

func (c *chatCtrl) GetMapping() []string {
	return []string{di.RegInfo("POST", "/earlyaccess/status", c.status)}
}

func NewChat() di.Controller { return &chatCtrl{} }

func Wire() { di.Provide(NewChat, di.Group("api")) }
