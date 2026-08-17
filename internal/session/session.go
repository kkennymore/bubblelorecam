package session

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
)

func NewToken() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "0000-0000"
	}
	return fmt.Sprintf("%s-%s",
		strings.ToUpper(hex.EncodeToString(b[0:2])),
		strings.ToUpper(hex.EncodeToString(b[2:4])),
	)
}
