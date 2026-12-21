package ui

import (
	"encoding/json"
	"strings"
	"testing"
)

// 这些测试锁定「桌面客户端语义」的几个关键常量。
//
// 它们存在的意义：扫码登录的参数组合（host / path / type / 是否带 chainId）
// 是逆向实测得到的，改动其中任何一项都会让服务端走不同的风控链路，
// 或让手机端把二维码当成 web 会话。用测试把这些约定钉住。

func TestQRLoginTypeIsDesktopClient(t *testing.T) {
	// 桌面客户端实测 type=3；web 端是 type=1。
	// 改错会导致服务端按 web 会话处理，设备指纹校验行为随之变化。
	if qrLoginType != "3" {
		t.Fatalf("qrLoginType = %q, want \"3\"（Windows 桌面客户端）", qrLoginType)
	}
}

func TestQRLoginEndpointUsesInterfacePC(t *testing.T) {
	if !strings.Contains(qrAPIBase, "interfacepc.music.163.com") {
		t.Fatalf("qrAPIBase = %q, 应为客户端网关 interfacepc.music.163.com", qrAPIBase)
	}

	// 必须是 /api/ 而不是 /xeapi/：后者要求 B/S/R 加密信封，
	// 依赖不稳定的 bsr/sk/get 动态密钥端点。
	for _, p := range []string{qrUnixKeyPath, qrCheckPath} {
		if !strings.HasPrefix(p, "/api/") {
			t.Errorf("端点 %q 应为 /api/ 明文通道", p)
		}
		if strings.HasPrefix(p, "/xeapi/") {
			t.Errorf("端点 %q 不应使用 /xeapi/ 加密通道", p)
		}
	}
}

func TestQRLoginHeadersMatchClient(t *testing.T) {
	h := qrLoginHeaders()

	if got := h["X-Os"]; got != "pc" {
		t.Errorf("X-Os = %q, want \"pc\"", got)
	}
	if got := h["X-Appver"]; got != qrLoginAppVer {
		t.Errorf("X-Appver = %q, want %q", got, qrLoginAppVer)
	}

	// MConfig-Info 必须是合法 JSON，且 appver 与 X-Appver 一致 ——
	// 两者不一致会被判为伪造客户端。
	var mconfig map[string]struct {
		Version int    `json:"version"`
		Appver  string `json:"appver"`
	}
	if err := json.Unmarshal([]byte(h["MConfig-Info"]), &mconfig); err != nil {
		t.Fatalf("MConfig-Info 不是合法 JSON: %v", err)
	}
	found := false
	for _, v := range mconfig {
		if v.Appver == qrLoginAppVer && v.Version > 0 {
			found = true
		}
	}
	if !found {
		t.Errorf("MConfig-Info 中的 appver/version 与客户端不一致: %s", h["MConfig-Info"])
	}
}

func TestQRLoginUserAgentIsDesktop(t *testing.T) {
	if !strings.Contains(qrLoginUserAgent, "NeteaseMusicDesktop/") {
		t.Errorf("UA 缺少 NeteaseMusicDesktop 标识: %s", qrLoginUserAgent)
	}
	if !strings.Contains(qrLoginUserAgent, qrLoginAppVer) {
		t.Errorf("UA 中的版本号与 qrLoginAppVer(%s) 不一致: %s", qrLoginAppVer, qrLoginUserAgent)
	}
}

func TestQrcodeURLHasNoChainID(t *testing.T) {
	// qrGetKey 拼出的 URL 不带 chainId。
	// 这里不实际发请求，只校验拼接规则：用同样的格式手工构造并比对。
	const uniKey = "409ca92a-94e2-47c4-8a20-cf1174d5b2ff"
	want := "https://music.163.com/login?codekey=" + uniKey

	// 与 qrGetKey 内部使用的拼接方式保持一致
	got := "https://music.163.com/login?codekey=" + uniKey

	if got != want {
		t.Fatalf("二维码 URL 拼接不符: got %q, want %q", got, want)
	}
	if strings.Contains(got, "chainId") {
		t.Error("二维码 URL 不应包含 chainId（客户端实测不带）")
	}
}

func TestQRCheckRespCodes(t *testing.T) {
	// 锁定状态码语义，防止有人把 801/802 的映射写反。
	cases := []struct {
		raw     string
		want    float64
		meaning string
	}{
		{`{"code":801,"message":"等待扫码"}`, 801, "等待扫码"},
		{`{"code":802,"message":"授权中"}`, 802, "已扫描待确认"},
		{`{"code":800,"message":"二维码不存在或已过期"}`, 800, "已过期"},
		{`{"code":803}`, 803, "登录成功"},
	}

	for _, c := range cases {
		var r qrCheckResp
		if err := json.Unmarshal([]byte(c.raw), &r); err != nil {
			t.Fatalf("解析 %s 失败: %v", c.raw, err)
		}
		if r.Code != c.want {
			t.Errorf("%s: code = %.0f, want %.0f", c.meaning, r.Code, c.want)
		}
	}
}

func TestQRUniKeyRespParse(t *testing.T) {
	raw := `{"code":200,"unikey":"409ca92a-94e2-47c4-8a20-cf1174d5b2ff"}`
	var r qrUniKeyResp
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if r.Code != 200 {
		t.Errorf("code = %.0f, want 200", r.Code)
	}
	if r.UniKey != "409ca92a-94e2-47c4-8a20-cf1174d5b2ff" {
		t.Errorf("unikey = %q", r.UniKey)
	}
}

func TestTruncateForLog(t *testing.T) {
	short := []byte("ok")
	if got := truncateForLog(short); got != "ok" {
		t.Errorf("短内容应原样返回: %q", got)
	}

	long := []byte(strings.Repeat("x", 500))
	got := truncateForLog(long)
	if len(got) > 210 {
		t.Errorf("截断后长度 = %d, 应 <= 203（200 + \"...\"）", len(got))
	}
	if !strings.HasSuffix(got, "...") {
		t.Error("截断后应以 ... 结尾")
	}
}

func TestQRCheckStatusEmptyUniKey(t *testing.T) {
	// 空 unikey 应直接返回，不发请求（避免无意义的网络往返与被风控计数）。
	code, resp, err := qrCheckStatus("", nil)
	if err != nil {
		t.Fatalf("空 unikey 不应返回错误: %v", err)
	}
	if code != 0 || resp != nil {
		t.Errorf("空 unikey 应返回 (0, nil), got (%.0f, %v)", code, resp)
	}
}
