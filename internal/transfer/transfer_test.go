package transfer

import "testing"

func TestSanitize(t *testing.T) {
	bad := []string{"", "/etc/passwd", "../x", "a/../../x", "a//b", "C:/x", `a\..\b`, "a/./b", "a/b\x00c"}
	for _, p := range bad {
		if _, err := sanitize(p); err == nil {
			t.Errorf("%q should be rejected", p)
		}
	}
	good := []string{"a.txt", "文件夹/子目录/报告 (1).docx", "dir/sub/.hidden"}
	for _, p := range good {
		if _, err := sanitize(p); err != nil {
			t.Errorf("%q rejected: %v", p, err)
		}
	}
}
