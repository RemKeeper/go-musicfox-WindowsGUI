package ui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/imroc/req/v3"
)

// 扫码登录客户端 —— 对齐网易云音乐桌面客户端（orpheus）实测行为。
//
// # 来源
//
// 本实现依据对 网易云音乐 PC 3.1.42.205594 的扫码登录流程插桩追踪
// （NCM_Plugin/evidence/login-trace/REPORT.md），实测得到的调用约定与原
// web 端 weapi 实现有若干关键差异：
//
//	维度        原 web 实现                桌面客户端实测
//	----------  ------------------------  --------------------------------
//	host        music.163.com             interfacepc.music.163.com
//	path        /weapi/login/qrcode/*     /api/login/qrcode/*
//	params      type=1 + noCheckToken     type=3 + secureCaptcha=""
//	二维码 URL  加 &chainId=<chainId>     不加 chainId
//	态码语义    801/802/800/803           同左（一致）
//
// 其中 type=3 表示「Windows 桌面端」来源；服务端据此走 PC 专用风控链路，
// 与 web 端的 type=1 在会话、设备指纹校验上不同。
//
// # 关于 /xeapi/ 加密信封
//
// 客户端线上报文实际走 /xeapi/ 前缀，请求体是 B/S/R 三段式信封
// （x-client-enc-state: ENCRYPTED），由原生 network.aegisEncrypt 产出。
// 复刻该链路需要先向 https://interface.music.163.com/api/bsr/sk/get 取动态
// 密钥；实测该端点不稳定（频繁 EOF），无法作为登录前置依赖。
//
// 因此这里采用 /api/ 明文通道承载客户端语义参数 —— 服务端对两者返回的
// 业务结果等价（code 801/802/800/803 与 unikey 均可正常获取），但不需要
// 动态密钥握手，可用性更高。
//
// # 为什么用 Chrome TLS 指纹
//
// 登录相关接口对 TLS ClientHello 有检测，标准 crypto/tls 特征与浏览器差异
// 较大，容易被判定为脚本并返回 462。req/v3 的 SetTLSFingerprintChrome()
// 让握手特征接近真实 Chrome。

const (
	// qrAPIBase 是桌面客户端使用的接口网关。
	qrAPIBase = "https://interfacepc.music.163.com"

	// qrUnixKeyPath / qrCheckPath 是扫码登录的两个端点。
	// 注意这里是 /api/ 而非客户端线上的 /xeapi/ —— 见文件头说明。
	qrUnixKeyPath = "/api/login/qrcode/unikey"
	qrCheckPath   = "/api/login/qrcode/client/login"

	// qrLoginType 是客户端实测的登录类型：3 = Windows 桌面端。
	qrLoginType = "3"

	// qrLoginAppVer 需与 MConfig-Info 中的 appver 保持一致。
	qrLoginAppVer = "3.1.42.205594"

	// qrLoginUserAgent 复刻桌面客户端 UA，服务端据此识别为 PC 客户端。
	qrLoginUserAgent = "Mozilla/5.0 (Windows NT 10.0; WOW64) AppleWebKit/537.36 " +
		"(KHTML, like Gecko) Safari/537.36 Chrome/91.0.4472.164 NeteaseMusicDesktop/" + qrLoginAppVer

	// qrMConfigInfo 是客户端的配置版本协商头。键为混淆后的配置项名，
	// version 1034240 对应 3.1.42 构建。
	qrMConfigInfo = `{"IuRPVVmc3WWul9fT":{"version":1034240,"appver":"3.1.42.205594"}}`

	// qrMaxAttempts 是单次请求的尝试次数。
	// 实测该网关偶发 EOF（连接被重置），重试可显著提升成功率。
	qrMaxAttempts = 3

	// qrRetryBackoff 是重试的退避基准。
	qrRetryBackoff = 300 * time.Millisecond
)

// qrLoginHeaders 返回桌面客户端的接口请求头。
func qrLoginHeaders() map[string]string {
	return map[string]string{
		"Accept":          "*/*",
		"Content-Type":    "application/x-www-form-urlencoded",
		"MConfig-Info":    qrMConfigInfo,
		"X-Os":            "pc",
		"X-Appver":        qrLoginAppVer,
		"X-Channelsource": "netease",
	}
}

// newQRLoginClient 构造带 Chrome TLS 指纹的客户端。
//
// cookieJar 可为 nil：取 unikey 时不应携带任何登录态 cookie，
// 否则服务端可能把请求并入既有会话，导致二维码绑定错误账号。
func newQRLoginClient(cookieJar http.CookieJar) *req.Client {
	return req.C().
		SetUserAgent(qrLoginUserAgent).
		SetCookieJar(cookieJar).
		SetTLSFingerprintChrome()
}

// qrUniKeyResp 是 unikey 接口的响应体。
type qrUniKeyResp struct {
	Code   float64 `json:"code"`
	UniKey string  `json:"unikey"`
}

// qrCheckResp 是扫码状态接口的响应体。
//
// code 语义（桌面客户端实测，与 web 端一致）：
//
//	801  等待扫码
//	802  已扫码，等待手机端确认
//	800  二维码不存在或已过期
//	803  登录成功（此时响应携带 MUSIC_U 等 cookie）
type qrCheckResp struct {
	Code    float64 `json:"code"`
	Message string  `json:"message"`
}

// qrPost 发送一次带重试的 POST，返回原始响应体。
//
// 重试仅针对传输层错误（EOF / 连接重置）；业务错误码不重试，
// 因为服务端已明确答复，重复请求只会加重风控计数。
func qrPost(c *req.Client, path string, form map[string]string) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt < qrMaxAttempts; attempt++ {
		if attempt > 0 {
			time.Sleep(qrRetryBackoff * time.Duration(attempt))
		}
		resp, err := c.R().
			SetHeaders(qrLoginHeaders()).
			SetFormData(form).
			Post(qrAPIBase + path)
		if err != nil {
			lastErr = err
			continue
		}
		return resp.Bytes(), nil
	}
	return nil, fmt.Errorf("二维码登录请求失败（已重试 %d 次）: %w", qrMaxAttempts, lastErr)
}

// qrGetKey 获取扫码登录的 unikey 与二维码内容。
//
// 对应桌面客户端的「取 key」阶段：页面初始化时调用一次，
// 用返回的 unikey 渲染二维码，随后每秒轮询 qrCheckStatus。
//
// 注意 qrcodeUrl 不带 chainId —— 客户端实测的二维码内容是
// "https://music.163.com/login?codekey=<unikey>"，不含 web 版的
// chainId 参数。带上 chainId 会让手机端识别为 web 会话。
func qrGetKey(_ http.CookieJar) (uniKey string, qrcodeUrl string, err error) {
	// 取 key 阶段必须无 cookie：newQRLoginClient(nil)
	body, err := qrPost(newQRLoginClient(nil), qrUnixKeyPath, map[string]string{
		"type":          qrLoginType,
		"secureCaptcha": "",
	})
	if err != nil {
		return "", "", err
	}

	var result qrUniKeyResp
	if err := json.Unmarshal(body, &result); err != nil {
		return "", "", fmt.Errorf("解析二维码响应失败: %w（原始响应: %s）", err, truncateForLog(body))
	}
	if result.Code != 200 || result.UniKey == "" {
		return "", "", fmt.Errorf("无法获取二维码, code: %.0f（原始响应: %s）",
			result.Code, truncateForLog(body))
	}

	return result.UniKey, "https://music.163.com/login?codekey=" + result.UniKey, nil
}

// qrCheckStatus 轮询扫码状态。
//
// 对应桌面客户端的轮询阶段：约每秒一次，直到返回 800/802/803。
// 登录成功（803）时服务端通过 Set-Cookie 下发 MUSIC_U，因此这里必须
// 绑定持久化 cookie jar，否则登录态会丢失。
func qrCheckStatus(uniKey string, cookieJar http.CookieJar) (code float64, respBytes []byte, err error) {
	if uniKey == "" {
		return 0, nil, nil
	}

	body, err := qrPost(newQRLoginClient(cookieJar), qrCheckPath, map[string]string{
		"type":          qrLoginType,
		"key":           uniKey,
		"secureCaptcha": "",
	})
	if err != nil {
		return 0, nil, err
	}

	var result qrCheckResp
	if err := json.Unmarshal(body, &result); err != nil {
		return 0, body, fmt.Errorf("解析扫码状态响应失败: %w（原始响应: %s）",
			err, truncateForLog(body))
	}

	return result.Code, body, nil
}

// truncateForLog 截断响应体用于错误消息，避免把整段 JSON 塞进日志。
func truncateForLog(b []byte) string {
	const maxLen = 200
	if len(b) <= maxLen {
		return string(b)
	}
	return string(b[:maxLen]) + "..."
}
