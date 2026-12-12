package listen

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestIsInUse(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{errors.New("listen tcp 127.0.0.1:8081: bind: address already in use"), true},
		{errors.New("Only one usage of each socket address (protocol/network address/port) is normally permitted."), true},
		{errors.New("listen tcp: address 999.1.1.1: invalid IP address"), false},
		{nil, false},
	}
	for _, c := range cases {
		if got := IsInUse(c.err); got != c.want {
			t.Fatalf("IsInUse(%v)=%v，期望 %v", c.err, got, c.want)
		}
	}
}

// 报错里必须同时给出手动可执行的信息：哪个端口、改哪个字段。
func TestExplainNamesPortAndField(t *testing.T) {
	err := Explain("控制台", "admin_listen", "127.0.0.1:8081",
		errors.New("listen tcp 127.0.0.1:8081: bind: address already in use"))
	if err == nil {
		t.Fatal("应返回错误")
	}
	msg := err.Error()
	for _, want := range []string{"控制台", "127.0.0.1:8081", "8081", "admin_listen"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("提示里缺少 %q: %s", want, msg)
		}
	}
	if strings.Contains(msg, "bind: address already in use") {
		t.Fatalf("不该把原始系统错误直接甩给用户: %s", msg)
	}
}

func TestExplainKeepsOtherErrors(t *testing.T) {
	err := Explain("对外服务", "listen", "127.0.0.1:8080", fmt.Errorf("地址非法"))
	if err == nil || !strings.Contains(err.Error(), "地址非法") {
		t.Fatalf("非占用类错误应保留原文: %v", err)
	}
}

func TestParseSSUsers(t *testing.T) {
	pid, name := parseSSUsers(`LISTEN 0 511 0.0.0.0:8081 0.0.0.0:* users:(("node",pid=4242,fd=20))`)
	if pid != "4242" || name != "node" {
		t.Fatalf("解析结果不对: pid=%q name=%q", pid, name)
	}
}

func TestOwnerMissingPortIsSafe(t *testing.T) {
	if got := Owner("127.0.0.1"); got != "" {
		t.Fatalf("没有端口时不该报出占用者: %q", got)
	}
}
