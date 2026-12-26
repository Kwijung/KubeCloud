package domain

import (
	"strings"
	"testing"
)

func TestAccountRules(t *testing.T) {
	for id, ok := range map[string]bool{"admin": true, "kim-minji": true, "7up": true, "a": false, "-ab": false, "Kim": false, "a b": false, "a/b": false, "": false, strings.Repeat("a", 32): true, strings.Repeat("a", 33): false} {
		if (CheckUserID(id) == nil) != ok {
			t.Errorf("user id %q: ok = %v", id, !ok)
		}
	}
	for id, ok := range map[string]bool{"platform2": true, "a": true, "a-b": false, "public": false, "2x": false, "Web": false, "": false, "a\n": false, strings.Repeat("a", 20): true, strings.Repeat("a", 21): false} {
		if (CheckProjectID(id) == nil) != ok {
			t.Errorf("project id %q: ok = %v", id, !ok)
		}
	}
	for password, ok := range map[string]bool{"123456789": false, "1234567890": true, strings.Repeat("a", 72): true, strings.Repeat("a", 73): false, strings.Repeat("가", 24): true, strings.Repeat("가", 25): false, "가나다라마": false} {
		if (CheckPassword(password) == nil) != ok {
			t.Errorf("password %q: ok = %v", password, !ok)
		}
	}
}
