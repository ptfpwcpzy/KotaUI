package app

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
	"github.com/ptfpwcpzy/KotaUI/internal/store"
)

func (a *App) inbounds(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, toPublicInbounds(a.store.Snapshot().Inbounds))
	case http.MethodPost:
		var request inboundPatchRequest
		if err := decodeJSON(r, &request); err != nil {
			badRequest(w, err)
			return
		}
		inbound := request.Inbound
		if request.UseIPv6 != nil {
			inbound.UseIPv6 = *request.UseIPv6
		}
		if request.Listen != nil {
			inbound.Listen = *request.Listen
		}
		resolveObfsPassword(&inbound, request.ObfsEnabled, request.ObfsPassword, "")
		if err := a.prepareRealityInbound(&inbound); err != nil {
			serverError(w, err)
			return
		}
		if inbound.Name == "" {
			inbound.Name = protocolDisplayName(inbound.Type)
		}
		if err := validateInbound(&inbound); err != nil {
			badRequest(w, err)
			return
		}
		inbound.ID = config.NewID()
		inbound.Enabled = true
		if err := a.mutate(func(s *config.State) error {
			if inbound.Port == 0 {
				port, err := randomUnusedInboundPort(a.runtime, *s, "")
				if err != nil {
					return err
				}
				inbound.Port = port
			}
			if err := validateReservedPortForState(inbound.Port, a.runtime, *s); err != nil {
				return err
			}
			if err := validateInboundPort(s.Inbounds, inbound, ""); err != nil {
				return err
			}
			s.Inbounds = append(s.Inbounds, inbound)
			return nil
		}); err != nil {
			badRequest(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, toPublicInbound(inbound))
	default:
		methodNotAllowed(w)
	}
}

// inboundPatchRequest 的指针字段区分未传与传空/false（见 PATCH 处理）。
// obfsEnabled 是页面用的混淆开关：密码本身不下发，保存时后端保留旧
// 密码或首次开启时生成，编辑入站不会换掉订阅里的 obfs-password。
// obfsPassword 仅为兼容旧请求保留。
type inboundPatchRequest struct {
	config.Inbound
	ObfsPassword *string `json:"obfsPassword"`
	ObfsEnabled  *bool   `json:"obfsEnabled"`
	UseIPv6      *bool   `json:"useIPv6"`
	Listen       *string `json:"listen"`
}

// resolveObfsPassword 按混淆开关定最终密码：关则清，开则优先保留
// 已存密码（订阅节点参数不变），没有已存才生成。没传开关时兼容
// 旧请求：传了 obfsPassword 用传的，没传保留已存。
func resolveObfsPassword(inbound *config.Inbound, enabled *bool, password *string, current string) {
	if inbound.Type != "hysteria2" {
		inbound.ObfsPassword = ""
		return
	}
	switch {
	case enabled != nil && !*enabled:
		inbound.ObfsPassword = ""
	case enabled != nil && current != "":
		inbound.ObfsPassword = current
	case enabled != nil && password != nil && *password != "":
		inbound.ObfsPassword = *password
	case enabled != nil:
		inbound.ObfsPassword = config.RandomHex(16)
	case password != nil:
		inbound.ObfsPassword = *password
	default:
		inbound.ObfsPassword = current
	}
}

func (a *App) inboundAction(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/inbounds/"), "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		badRequest(w, errors.New("入站 ID 不能为空"))
		return
	}
	id := parts[0]
	switch r.Method {
	case http.MethodDelete:
		err := a.mutate(func(s *config.State) error {
			for i, value := range s.Inbounds {
				if value.ID == id {
					s.Inbounds = append(s.Inbounds[:i], s.Inbounds[i+1:]...)
					s.Clients = detachInboundFromClients(s.Clients, id)
					return nil
				}
			}
			return errors.New("入站不存在")
		})
		if err != nil {
			badRequest(w, err)
			return
		}
	case http.MethodPatch:
		// 指针字段区分“没传”和“传空/false”：obfsPassword 传空是
		// 关混淆，useIPv6 传 false 是关 IPv6 分享，都不能当没传保留原值。
		var patch inboundPatchRequest
		if err := decodeJSON(r, &patch); err != nil {
			badRequest(w, err)
			return
		}
		incoming := patch.Inbound
		for _, current := range a.store.Snapshot().Inbounds {
			if current.ID != id {
				continue
			}
			// 前端编辑表单不回传这些字段：没传时保留原值，
			// 不能清空，更不能在校验时被重新随机生成导致客户端断连。
			if incoming.ServerPassword == "" {
				incoming.ServerPassword = current.ServerPassword
			}
			resolveObfsPassword(&incoming, patch.ObfsEnabled, patch.ObfsPassword, current.ObfsPassword)
			if patch.UseIPv6 != nil {
				incoming.UseIPv6 = *patch.UseIPv6
			} else if patch.Listen == nil {
				incoming.UseIPv6 = current.UseIPv6
			}
			if patch.Listen != nil {
				incoming.Listen = *patch.Listen
			} else if patch.UseIPv6 == nil {
				incoming.Listen = current.Listen
			}
			if incoming.Network == "" {
				incoming.Network = current.Network
			}
			if incoming.Type == "reality" {
				if incoming.PrivateKey == "" {
					incoming.PrivateKey = current.PrivateKey
				}
				if incoming.PublicKey == "" {
					incoming.PublicKey = current.PublicKey
				}
				if incoming.ShortID == "" {
					incoming.ShortID = current.ShortID
				}
			}
			break
		}
		if err := a.prepareRealityInbound(&incoming); err != nil {
			serverError(w, err)
			return
		}
		if err := validateInbound(&incoming); err != nil {
			badRequest(w, err)
			return
		}
		if err := a.mutate(func(s *config.State) error {
			if incoming.Port == 0 {
				port, err := randomUnusedInboundPort(a.runtime, *s, id)
				if err != nil {
					return err
				}
				incoming.Port = port
			}
			if err := validateReservedPortForState(incoming.Port, a.runtime, *s); err != nil {
				return err
			}
			if err := validateInboundPort(s.Inbounds, incoming, id); err != nil {
				return err
			}
			for i := range s.Inbounds {
				if s.Inbounds[i].ID == id {
					incoming.ID = id
					incoming.Enabled = s.Inbounds[i].Enabled
					s.Inbounds[i] = incoming
					return nil
				}
			}
			return errors.New("入站不存在")
		}); err != nil {
			badRequest(w, err)
			return
		}
	case http.MethodPost:
		if len(parts) != 2 || parts[1] != "toggle" {
			methodNotAllowed(w)
			return
		}
		if err := a.mutate(func(s *config.State) error {
			for i := range s.Inbounds {
				if s.Inbounds[i].ID == id {
					s.Inbounds[i].Enabled = !s.Inbounds[i].Enabled
					return nil
				}
			}
			return errors.New("入站不存在")
		}); err != nil {
			badRequest(w, err)
			return
		}
	default:
		methodNotAllowed(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *App) clients(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		a.resetMonth()
		a.syncTraffic()
		snapshot := a.store.Snapshot()
		clients := make([]config.Client, 0, len(snapshot.Clients)+1)
		clients = append(clients, snapshot.Clients...)
		if relay := snapshot.Settings.Relay; relay.Enabled && relay.Role == "landing" {
			traffic := snapshot.RelayTraffic
			clients = append(clients, config.Client{ID: "relay", Username: "中转主机A", Relay: true, InboundIDs: []string{}, UsedBytes: traffic.UsedBytes, MonthlyUsedBytes: traffic.MonthlyUsedBytes, DailyUsedBytes: traffic.DailyUsedBytes})
		}
		writeJSON(w, http.StatusOK, toPublicClients(clients))
	case http.MethodPost:
		var request clientCreateRequest

		if err := decodeJSON(r, &request); err != nil {
			badRequest(w, err)
			return
		}
		client := request.Client
		client.SubscriptionSuffix = ""
		// 新客户端的用量与状态一律从零开始，不接受请求里带入的旧账。
		client.UsedBytes = 0
		client.UploadBytes = 0
		client.DownloadBytes = 0
		client.MonthlyUsedBytes = 0
		client.MonthlyDownloadBytes = 0
		client.DailyUsedBytes = 0
		client.DailyHistory = nil
		client.Paused = false
		client.Relay = false
		client.LastActiveAt = time.Time{}
		var err error
		client.ExpiresAt, err = resolveClientExpiry("", client.ExpiresAt, request.ExpiryUnit, request.ExpiryAmount, time.Now())
		if err != nil {
			badRequest(w, err)
			return
		}
		if err := validateClientInput(client); err != nil {
			badRequest(w, err)
			return
		}
		client.ID = config.NewID()
		client.CreatedAt = time.Now().UTC()
		client.Month = time.Now().In(config.PanelLocation).Format("2006-01")
		client.DailyDate = time.Now().In(config.PanelLocation).Format("2006-01-02")
		client.Credentials = map[string]string{}
		client.TUICPasswords = map[string]string{}
		err = a.mutate(func(s *config.State) error {
			if s.Settings.Relay.Username != "" && s.Settings.Relay.Username == client.Username {
				return errors.New("用户名与中转账号重名")
			}
			for _, existing := range s.Clients {
				if existing.Username == client.Username {
					return errors.New("用户名已存在")
				}
			}
			available := map[string]string{}
			for _, in := range s.Inbounds {
				available[in.ID] = in.Type
			}
			for _, id := range client.InboundIDs {
				protocol, exists := available[id]
				if !exists {
					return errors.New("选择的入站不存在")
				}
				credential, tuicPassword := newClientCredentials(protocol)
				client.Credentials[id] = credential
				if tuicPassword != "" {
					client.TUICPasswords[id] = tuicPassword
				}
			}
			if request.RandomSubscriptionSuffix == nil || *request.RandomSubscriptionSuffix {
				suffix, err := uniqueSubscriptionSuffix(s.Clients, client.Username)
				if err != nil {
					return err
				}
				client.SubscriptionSuffix = suffix
			}
			if err := validateUniqueSubscriptionID(s.Clients, client, ""); err != nil {
				return err
			}
			s.Clients = append(s.Clients, client)
			return nil
		})
		if err != nil {
			badRequest(w, err)
			return
		}
		a.syncSpeedLimits()
		a.enforceMaxOnlineIPs()
		writeJSON(w, http.StatusCreated, toPublicClient(client))
	default:
		methodNotAllowed(w)
	}
}

type clientCreateRequest struct {
	clientExpiryRequest
	RandomSubscriptionSuffix *bool `json:"randomSubscriptionSuffix"`
	// 前端表单回传的原始字段（已换算成 *Bytes 等正式字段），
	// 仅为兼容严格 JSON 解码而声明，值本身不用。
	Note        json.RawMessage `json:"note,omitempty"`
	Inbound     json.RawMessage `json:"inbound,omitempty"`
	Total       json.RawMessage `json:"total,omitempty"`
	Monthly     json.RawMessage `json:"monthly,omitempty"`
	Daily       json.RawMessage `json:"daily,omitempty"`
	ExpiryYear  json.RawMessage `json:"expiryYear,omitempty"`
	ExpiryMonth json.RawMessage `json:"expiryMonth,omitempty"`
	ExpiryDay   json.RawMessage `json:"expiryDay,omitempty"`
	SpeedLimit  json.RawMessage `json:"speedLimit,omitempty"`
}

type clientExpiryRequest struct {
	config.Client
	ExpiryUnit   string `json:"expiryUnit"`
	ExpiryAmount int    `json:"expiryAmount"`
}

func newClientCredentials(protocol string) (credential, tuicPassword string) {
	switch protocol {
	case "reality":
		return config.RandomUUID(), ""
	case "shadowsocks2022":
		return config.RandomBase64(32), ""
	case "tuic":
		return config.RandomUUID(), config.RandomToken(16)
	default:
		return config.RandomToken(16), ""
	}
}

func (a *App) clientAction(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/clients/"), "/")
	if len(parts) == 1 && parts[0] != "" && r.Method == http.MethodPatch {
		var request clientCreateRequest
		if err := decodeJSON(r, &request); err != nil {
			badRequest(w, err)
			return
		}
		if err := a.updateClient(parts[0], request); err != nil {
			badRequest(w, err)
			return
		}
		// 保存后立即同步一次限速：开关拨动后不用等下一拍。
		a.syncSpeedLimits()
		a.enforceMaxOnlineIPs()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	if len(parts) < 2 || r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	id, action := parts[0], parts[1]
	if action == "reset" {
		// 重置前强制同步：15 秒节流会吞掉刚产生的流量，
		// 重置后又被下一拍同步加回来，看起来像没重置。
		a.syncTrafficForce()
	}
	err := a.mutate(func(s *config.State) error {
		for i := range s.Clients {
			if s.Clients[i].ID != id {
				continue
			}
			c := &s.Clients[i]
			switch action {
			case "pause":
				c.Paused = true
			case "resume":
				c.Paused = false
			case "reset":
				c.UsedBytes = 0
				c.UploadBytes = 0
				c.DownloadBytes = 0
				c.MonthlyUsedBytes = 0
				c.MonthlyDownloadBytes = 0
				c.DailyUsedBytes = 0
			case "rotate":
				types := make(map[string]string, len(s.Inbounds))
				for _, inbound := range s.Inbounds {
					types[inbound.ID] = inbound.Type
				}
				if c.TUICPasswords == nil {
					c.TUICPasswords = map[string]string{}
				}
				for inboundID := range c.Credentials {
					credential, tuicPassword := newClientCredentials(types[inboundID])
					c.Credentials[inboundID] = credential
					if tuicPassword != "" {
						c.TUICPasswords[inboundID] = tuicPassword
					} else {
						delete(c.TUICPasswords, inboundID)
					}
				}
				// 轮换凭据必须同时换订阅随机串，否则旧订阅链接
				// 还能拉到新凭据，轮换等于没轮换。原来没开随机串的
				// 也补上：轮换的语义就是让旧链接失效。
				suffix, err := uniqueSubscriptionSuffix(s.Clients, c.Username)
				if err != nil {
					return err
				}
				c.SubscriptionSuffix = suffix
			case "delete":
				s.Clients = append(s.Clients[:i], s.Clients[i+1:]...)
			default:
				return errors.New("未知客户端操作")
			}
			return nil
		}
		return errors.New("客户端不存在")
	})
	if err != nil {
		badRequest(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *App) updateClient(id string, request clientCreateRequest) error {
	return a.mutate(func(s *config.State) error {
		var target *config.Client
		for i := range s.Clients {
			if s.Clients[i].ID == id {
				target = &s.Clients[i]
				break
			}
		}
		if target == nil {
			return errors.New("客户端不存在")
		}
		incoming := request.Client
		var err error
		incoming.ExpiresAt, err = resolveClientExpiry(target.ExpiresAt, incoming.ExpiresAt, request.ExpiryUnit, request.ExpiryAmount, time.Now())
		if err != nil {
			return err
		}
		if err := validateClientInput(incoming); err != nil {
			return err
		}
		if s.Settings.Relay.Username != "" && s.Settings.Relay.Username == incoming.Username {
			return errors.New("用户名与中转账号重名")
		}
		for _, other := range s.Clients {
			if other.ID != id && other.Username == incoming.Username {
				return errors.New("用户名已存在")
			}
		}
		types := make(map[string]string, len(s.Inbounds))
		for _, inbound := range s.Inbounds {
			types[inbound.ID] = inbound.Type
		}
		credentials := map[string]string{}
		tuicPasswords := map[string]string{}
		for _, inboundID := range incoming.InboundIDs {
			protocol, exists := types[inboundID]
			if !exists {
				return errors.New("选择的入站不存在")
			}
			secret := target.Credentials[inboundID]
			if protocol == "tuic" {
				password := target.TUICPasswords[inboundID]
				if !config.ValidUUID(secret) || password == "" {
					secret, password = newClientCredentials(protocol)
				}
				tuicPasswords[inboundID] = password
			} else if secret == "" {
				secret, _ = newClientCredentials(protocol)
			}
			credentials[inboundID] = secret
		}
		target.Username = incoming.Username
		target.InboundIDs = incoming.InboundIDs
		target.Credentials = credentials
		target.TUICPasswords = tuicPasswords
		target.TotalLimitBytes = incoming.TotalLimitBytes
		target.MonthlyLimitBytes = incoming.MonthlyLimitBytes
		target.DailyLimitBytes = incoming.DailyLimitBytes
		target.ExpiresAt = incoming.ExpiresAt
		target.MaxOnlineIPs = incoming.MaxOnlineIPs
		target.SpeedLimitEnabled = incoming.SpeedLimitEnabled
		target.SpeedLimitKBps = incoming.SpeedLimitKBps
		if request.RandomSubscriptionSuffix != nil {
			if *request.RandomSubscriptionSuffix {
				if target.SubscriptionSuffix == "" {
					suffix, err := uniqueSubscriptionSuffix(s.Clients, target.Username)
					if err != nil {
						return err
					}
					target.SubscriptionSuffix = suffix
				}
			} else {
				target.SubscriptionSuffix = ""
			}
		}
		if err := validateUniqueSubscriptionID(s.Clients, *target, id); err != nil {
			return err
		}
		return nil
	})
}

func resolveClientExpiry(current, legacyDate, unit string, amount int, now time.Time) (string, error) {
	if unit == "" {
		return legacyDate, nil
	}
	if unit == "keep" {
		return current, nil
	}
	if unit == "none" {
		return "", nil
	}
	// 封顶 100 年：再大生成的日期年份超过 4 位，之后解析不回来，
	// 客户端会被判成已到期。
	maxAmount := map[string]int{"day": 36525, "month": 1200, "year": 100}
	limit, known := maxAmount[unit]
	if !known {
		return "", errors.New("有效期单位无效")
	}
	if amount < 1 || amount > limit {
		return "", fmt.Errorf("有效期数量必须在 1–%d 之间", limit)
	}
	localNow := now.In(config.PanelLocation)
	base := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, config.PanelLocation)
	switch unit {
	case "day":
		return base.AddDate(0, 0, amount).Format("2006-01-02"), nil
	case "month":
		return addCalendarMonths(base, amount).Format("2006-01-02"), nil
	default: // year
		return addCalendarMonths(base, amount*12).Format("2006-01-02"), nil
	}
}

func addCalendarMonths(base time.Time, months int) time.Time {
	monthIndex := int(base.Month()) - 1 + months
	year := base.Year() + monthIndex/12
	month := time.Month(monthIndex%12 + 1)
	lastDay := time.Date(year, month+1, 0, 0, 0, 0, 0, base.Location()).Day()
	day := base.Day()
	if day > lastDay {
		day = lastDay
	}
	return time.Date(year, month, day, 0, 0, 0, 0, base.Location())
}

func clientSubscriptionID(client config.Client) string {
	if client.SubscriptionSuffix == "" {
		return client.Username
	}
	return client.SubscriptionSuffix + "/" + client.Username
}

func validateUniqueSubscriptionID(clients []config.Client, candidate config.Client, excludeID string) error {
	identifier := clientSubscriptionID(candidate)
	if identifier == "" {
		return errors.New("订阅标识不能为空")
	}
	for _, client := range clients {
		if client.ID != excludeID && clientSubscriptionID(client) == identifier {
			return errors.New("订阅地址与已有客户端冲突，请修改用户名后重试")
		}
	}
	return nil
}

func uniqueSubscriptionSuffix(clients []config.Client, username string) (string, error) {
	for range 32 {
		suffix := config.RandomLetters(8)
		candidate := suffix + "/" + username
		used := false
		for _, client := range clients {
			if clientSubscriptionID(client) == candidate {
				used = true
				break
			}
		}
		if !used {
			return suffix, nil
		}
	}
	return "", errors.New("无法生成唯一订阅标识，请重试")
}

func (a *App) prepareRealityInbound(v *config.Inbound) error {
	if v.Type != "reality" {
		return nil
	}
	if v.HandshakePort == 0 {
		v.HandshakePort = 443
	}
	if v.SNI == "" {
		v.SNI = v.HandshakeServer
	}
	if v.ShortID == "" {
		v.ShortID = config.RandomHex(8)
	}
	if validRealityKeyPair(v.PrivateKey, v.PublicKey) {
		return nil
	}
	privateKey, publicKey, err := generateRealityKeypair(a.runtime.SingBoxBin)
	if err != nil {
		return err
	}
	v.PrivateKey = privateKey
	v.PublicKey = publicKey
	return nil
}

func validRealityKey(value string) bool {
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(value))
	return err == nil && len(decoded) == 32
}

func validRealityKeyPair(privateKey, publicKey string) bool {
	if !validRealityKey(privateKey) || !validRealityKey(publicKey) {
		return false
	}
	// 格式对不等于配对：公钥必须能由私钥经 X25519 推出，
	// 否则订阅里的 pbk 与核心私钥对不上，节点连不上还难排查。
	privRaw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(privateKey))
	if err != nil {
		return false
	}
	pubRaw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(publicKey))
	if err != nil {
		return false
	}
	priv, err := ecdh.X25519().NewPrivateKey(privRaw)
	if err != nil {
		return false
	}
	derived := priv.PublicKey().Bytes()
	if len(derived) != len(pubRaw) {
		return false
	}
	diff := byte(0)
	for i := range derived {
		diff |= derived[i] ^ pubRaw[i]
	}
	return diff == 0
}

// randomUnusedInboundPort 在 20000–54999 里随机挑一个未被入站、
// 保留服务端口和中转落地端口占用的端口。调用方须在提交锁内调用，
// 查重与落盘之间不会有并发新建插队。
func randomUnusedInboundPort(runtime config.Runtime, state config.State, excludeID string) (int, error) {
	used := map[int]bool{}
	for port := range reservedServicePortsForState(runtime, state) {
		used[port] = true
	}
	for _, inbound := range state.Inbounds {
		if inbound.ID != excludeID {
			used[inbound.Port] = true
		}
	}
	for range 200 {
		value, err := rand.Int(rand.Reader, big.NewInt(35000))
		if err != nil {
			return 0, errors.New("无法生成随机端口")
		}
		port := 20000 + int(value.Int64())
		if !used[port] {
			return port, nil
		}
	}
	return 0, errors.New("无法生成未占用的随机端口，请手动填写端口")
}

func generateRealityKeypair(binary string) (string, string, error) {
	if !filePresent(binary) {
		return "", "", errors.New("未找到 sing-box，无法自动生成 REALITY 密钥")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	output, err := exec.CommandContext(ctx, binary, "generate", "reality-keypair").CombinedOutput()
	cancel()
	if err != nil {
		return "", "", fmt.Errorf("生成 REALITY 密钥失败：%s", strings.TrimSpace(string(output)))
	}
	var privateKey, publicKey string
	for _, line := range strings.Split(string(output), "\n") {
		key, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		switch strings.TrimSpace(strings.ToLower(key)) {
		case "privatekey", "private key":
			privateKey = strings.TrimSpace(value)
		case "publickey", "public key":
			publicKey = strings.TrimSpace(value)
		}
	}
	if !validRealityKeyPair(privateKey, publicKey) {
		return "", "", errors.New("sing-box 未返回有效的 REALITY 密钥")
	}
	return privateKey, publicKey, nil
}

func validateInbound(v *config.Inbound) error {
	v.Name = strings.TrimSpace(v.Name)
	if v.Name == "" {
		v.Name = protocolDisplayName(v.Type)
	}
	if v.Name == "" {
		return errors.New("入站名称不能为空")
	}
	if len([]rune(v.Name)) > 64 {
		return errors.New("入站名称不能超过 64 个字符")
	}
	if v.UseIPv6 {
		v.Listen = "::"
	} else if v.Listen == "" || v.Listen == "::" {
		v.Listen = "0.0.0.0"
	}
	if net.ParseIP(v.Listen) == nil {
		return errors.New("监听地址必须是有效的 IP 地址")
	}
	// 端口 0 表示由后端随机分配未占用端口（新建入站用），
	// 分配在提交锁内查重后完成，见 randomUnusedInboundPort。
	if v.Port != 0 && (v.Port < 1024 || v.Port > 65535) {
		return errors.New("端口必须在 1024–65535 之间")
	}
	if v.UseIPv6 && !hasGlobalIPv6() {
		return errors.New("已开启 IPv6 分享，但服务器未检测到公网 IPv6 地址")
	}
	if v.Type != "hysteria2" && v.Type != "tuic" {
		v.SelfSignedCert = false
	}
	if v.Type != "hysteria2" {
		v.ObfsPassword = ""
	}
	switch v.Type {
	case "reality":
		if v.HandshakeServer == "" || v.SNI == "" || v.PrivateKey == "" || v.PublicKey == "" {
			return errors.New("REALITY 目标、SNI 和密钥不能为空")
		}
		server, err := normalizeSNIHost(v.HandshakeServer)
		if err != nil {
			return fmt.Errorf("REALITY 目标无效：%w", err)
		}
		sni, err := normalizeSNIHost(v.SNI)
		if err != nil {
			return fmt.Errorf("REALITY SNI 无效：%w", err)
		}
		v.HandshakeServer, v.SNI = server, sni
		if v.HandshakePort == 0 {
			v.HandshakePort = 443
		}
		if v.HandshakePort < 1 || v.HandshakePort > 65535 {
			return errors.New("REALITY 目标端口必须在 1–65535 之间")
		}
		if v.ShortID == "" {
			v.ShortID = config.RandomHex(8)
		}
	case "hysteria2":
		// TLS server_name 固定使用安装域名（runtime.Domain），此处不再强制要求；
		// 若传入则做格式归一化，保持历史数据干净。
		if v.SNI != "" {
			sni, err := normalizeSNIHost(v.SNI)
			if err != nil {
				return fmt.Errorf("Hysteria 2 TLS server_name 无效：%w", err)
			}
			v.SNI = sni
		}
		if v.UpMbps == 0 {
			v.UpMbps = 500
		}
		if v.DownMbps == 0 {
			v.DownMbps = 500
		}
		if v.UpMbps < 1 || v.UpMbps > 100000 || v.DownMbps < 1 || v.DownMbps > 100000 {
			return errors.New("Hysteria 2 上下行带宽必须在 1–100000 Mbps 之间")
		}
	case "shadowsocks2022":
		if v.ServerPassword == "" {
			v.ServerPassword = config.RandomBase64(32)
		}
		if !validSS2022Key(v.ServerPassword) {
			return errors.New("Shadowsocks 服务端密钥必须是 32 字节 Base64")
		}
	case "tuic":
	default:
		return errors.New("仅支持 VLESS Reality、Hysteria2、TUIC、Shadowsocks")
	}
	return nil
}

func validSS2022Key(value string) bool {
	decoded, err := base64.StdEncoding.DecodeString(value)
	return err == nil && len(decoded) == 32
}

func normalizeProtocolSecrets(s *store.Store, singBoxBin string) error {
	return s.Update(func(state *config.State) error {
		types := make(map[string]string, len(state.Inbounds))
		for _, inbound := range state.Inbounds {
			types[inbound.ID] = inbound.Type
		}
		for i := range state.Inbounds {
			inbound := &state.Inbounds[i]
			if inbound.Type == "reality" && !validRealityKeyPair(inbound.PrivateKey, inbound.PublicKey) {
				privateKey, publicKey, err := generateRealityKeypair(singBoxBin)
				if err != nil {
					// 密钥修复失败只告警：该入站不可用，但不能拖垮整个面板启动，
					// 其它入站和面板本身还要能用（用户可在面板里删掉或重建它）。
					log.Printf("警告：修复 REALITY 入站 %q 的密钥失败，该入站暂不可用：%v", inbound.Name, err)
				} else {
					inbound.PrivateKey = privateKey
					inbound.PublicKey = publicKey
				}
			}
			if inbound.Type == "shadowsocks2022" && !validSS2022Key(inbound.ServerPassword) {
				inbound.ServerPassword = config.RandomBase64(32)
			}
		}
		for i := range state.Clients {
			if state.Clients[i].TUICPasswords == nil {
				state.Clients[i].TUICPasswords = map[string]string{}
			}
			for id := range state.Clients[i].Credentials {
				if types[id] == "reality" && !config.ValidUUID(state.Clients[i].Credentials[id]) {
					state.Clients[i].Credentials[id] = config.RandomUUID()
				}
				if types[id] == "shadowsocks2022" && !validSS2022Key(state.Clients[i].Credentials[id]) {
					state.Clients[i].Credentials[id] = config.RandomBase64(32)
				}
				if types[id] == "tuic" {
					if !config.ValidUUID(state.Clients[i].Credentials[id]) {
						state.Clients[i].Credentials[id] = config.RandomUUID()
					}
					if state.Clients[i].TUICPasswords[id] == "" {
						state.Clients[i].TUICPasswords[id] = config.RandomToken(16)
					}
				}
			}
		}
		return nil
	})
}

func hasGlobalIPv6() bool {
	interfaces, err := net.Interfaces()
	if err != nil {
		return false
	}
	for _, iface := range interfaces {
		addresses, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, address := range addresses {
			var ip net.IP
			switch value := address.(type) {
			case *net.IPNet:
				ip = value.IP
			case *net.IPAddr:
				ip = value.IP
			}
			if ip != nil && ip.To4() == nil && ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLinkLocalUnicast() {
				return true
			}
		}
	}
	return false
}
