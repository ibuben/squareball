// Package discover находит почтовый сервер домена по DNS: MX-записи в порядке
// приоритета, без MX — сам домен (RFC 5321, 5.1). Хост, который указывает на
// свой сервер (имя из конфига или адрес этой машины), считается локальным:
// такие домены обслуживает imap/smtp из конфига.
package discover

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"

	"github.com/ibuben/squareball/internal/netguard"
)

var (
	// ErrNoMail — домен не принимает почту (null MX, RFC 7505) или его нет в DNS.
	ErrNoMail = errors.New("domain has no mail server")
	// ErrPrivate — все найденные серверы во внутренних сетях, а это запрещено.
	ErrPrivate = errors.New("mail server is in a private network")
)

// Resolver — нужная часть net.Resolver (подменяется в тестах).
type Resolver interface {
	LookupMX(ctx context.Context, name string) ([]*net.MX, error)
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// Route — куда идти за почтой домена.
type Route struct {
	// Local — домен обслуживает свой сервер (imap/smtp из конфига).
	Local bool
	// Hosts — внешние серверы в порядке приоритета (если не Local).
	Hosts []string
}

type Finder struct {
	Resolver     Resolver
	LocalDomains []string // всегда свой сервер, без DNS
	LocalHosts   []string // имена своего сервера: imap.host, smtp.host, local_mx
	MaxHosts     int
	AllowPrivate bool
	// LocalAddrs — адреса этой машины; nil — берутся из сетевых интерфейсов.
	LocalAddrs func() []net.IP
}

func normHost(h string) string { return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".") }

// Find определяет маршрут для домена.
func (f *Finder) Find(ctx context.Context, domain string) (Route, error) {
	domain = normHost(domain)
	if domain == "" {
		return Route{}, ErrNoMail
	}
	for _, d := range f.LocalDomains {
		if normHost(d) == domain {
			return Route{Local: true}, nil
		}
	}
	hosts, err := f.mxHosts(ctx, domain)
	if err != nil {
		return Route{}, err
	}
	if len(hosts) > f.maxHosts() {
		hosts = hosts[:f.maxHosts()]
	}
	local := map[string]bool{}
	for _, h := range f.LocalHosts {
		if h = normHost(h); h != "" {
			local[h] = true
		}
	}
	// Адреса своего сервера: интерфейсы машины и адреса imap.host и т. п.
	// Сравниваем лениво — только если имя не совпало.
	var own []net.IP
	ownLoaded := false
	loadOwn := func() {
		if ownLoaded {
			return
		}
		ownLoaded = true
		if f.LocalAddrs != nil {
			own = f.LocalAddrs()
		} else {
			own = interfaceAddrs()
		}
		for h := range local {
			if ip := net.ParseIP(h); ip != nil {
				own = append(own, ip)
				continue
			}
			if addrs, err := f.Resolver.LookupIPAddr(ctx, h); err == nil {
				for _, a := range addrs {
					own = append(own, a.IP)
				}
			}
		}
	}
	var out []string
	sawPrivate := false
	for _, h := range hosts {
		if local[h] {
			return Route{Local: true}, nil
		}
		addrs, err := f.Resolver.LookupIPAddr(ctx, h)
		if err != nil || len(addrs) == 0 {
			continue // хост MX без адресов — пробуем следующий
		}
		loadOwn()
		private := false
		for _, a := range addrs {
			for _, ip := range own {
				if ip.Equal(a.IP) && !ip.IsLoopback() {
					return Route{Local: true}, nil
				}
			}
			if !netguard.Public(a.IP) {
				private = true
			}
		}
		if private && !f.AllowPrivate {
			sawPrivate = true
			continue
		}
		out = append(out, h)
	}
	if len(out) == 0 {
		if sawPrivate {
			return Route{}, ErrPrivate
		}
		return Route{}, fmt.Errorf("%w: no reachable hosts for %s", ErrNoMail, domain)
	}
	return Route{Hosts: out}, nil
}

func (f *Finder) maxHosts() int {
	if f.MaxHosts <= 0 {
		return 3
	}
	return f.MaxHosts
}

// mxHosts — имена MX по приоритету; без MX-записей — сам домен.
func (f *Finder) mxHosts(ctx context.Context, domain string) ([]string, error) {
	mx, err := f.Resolver.LookupMX(ctx, domain)
	var de *net.DNSError
	if err != nil && !(errors.As(err, &de) && de.IsNotFound) {
		if len(mx) == 0 {
			return nil, fmt.Errorf("mx lookup %s: %w", domain, err)
		}
		// Go возвращает годные записи вместе с ошибкой о негодных — берём годные.
	}
	if len(mx) == 0 {
		return []string{domain}, nil
	}
	sort.SliceStable(mx, func(i, j int) bool { return mx[i].Pref < mx[j].Pref })
	var hosts []string
	seen := map[string]bool{}
	for _, m := range mx {
		h := normHost(m.Host)
		if h == "" {
			continue // null MX "."
		}
		if !seen[h] {
			seen[h] = true
			hosts = append(hosts, h)
		}
	}
	if len(hosts) == 0 {
		return nil, ErrNoMail
	}
	return hosts, nil
}

func interfaceAddrs() []net.IP {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var out []net.IP
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			out = append(out, n.IP)
		}
	}
	return out
}
