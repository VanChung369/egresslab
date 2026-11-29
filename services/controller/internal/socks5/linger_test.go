package socks5

import "time"

// Refused test clients rarely close their side; keep the linger after a refusal short.
func init() { refuseLinger = 100 * time.Millisecond }
