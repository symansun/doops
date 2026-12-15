package server

import (
	"time"
)

func webhookTS(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
