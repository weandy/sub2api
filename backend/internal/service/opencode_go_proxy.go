package service

import (
	"errors"
	"net/netip"
	"strconv"
	"strings"
	"unicode"

	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyurl"
)

var errOpenCodeGoProxyInvalid = errors.New("proxy_binding_invalid")

func isOpenCodeGoSubscription(account *Account) bool {
	return account != nil && account.Type == AccountTypeAPIKey && account.IsOpenCodeGoPlan()
}

func openCodeGoBoundProxyURL(account *Account) (string, error) {
	if account == nil {
		return "", errOpenCodeGoProxyInvalid
	}
	if account.ProxyID == nil {
		return "", nil
	}
	proxy := account.Proxy
	if *account.ProxyID <= 0 || proxy == nil || proxy.ID != *account.ProxyID || proxy.Port < 1 || proxy.Port > 65535 {
		return "", errOpenCodeGoProxyInvalid
	}
	host := proxy.Host
	if host == "" || strings.ContainsAny(host, `/\?#@[]%`) || strings.IndexFunc(host, func(char rune) bool { return unicode.IsSpace(char) || unicode.IsControl(char) }) >= 0 {
		return "", errOpenCodeGoProxyInvalid
	}
	if strings.Contains(host, ":") {
		if address, err := netip.ParseAddr(host); err != nil || !address.Is6() {
			return "", errOpenCodeGoProxyInvalid
		}
	}
	validated, parsed, err := proxyurl.Parse(proxy.URL())
	if err != nil || parsed == nil || parsed.Hostname() != host || parsed.Port() != strconv.Itoa(proxy.Port) || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" || !strings.EqualFold(proxy.Protocol, parsed.Scheme) && !strings.EqualFold(proxy.Protocol, "socks5") {
		return "", errOpenCodeGoProxyInvalid
	}
	return validated, nil
}
