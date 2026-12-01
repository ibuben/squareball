package api

import (
	"context"
	"errors"
	"net"

	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/ibuben/squareball/internal/config"
	"github.com/ibuben/squareball/internal/discover"
	"github.com/ibuben/squareball/internal/mail"
	"github.com/ibuben/squareball/internal/session"
)

// Режим autodiscover: вход по паролю на сервер домена из адреса, найденный по MX.
// Сессии из панели (SSO, мастер-учётка) и домены своего сервера работают как
// раньше — через imap/smtp из конфига.

var errNoMailServer = errors.New("mail server for the domain not found")

func newFinder(cfg *config.Config) *discover.Finder {
	d := cfg.Discovery
	if !d.Enabled {
		return nil
	}
	local := append([]string{cfg.IMAP.Host, cfg.SMTP.Host}, d.LocalMX...)
	return &discover.Finder{
		Resolver:     net.DefaultResolver,
		LocalDomains: d.LocalDomains,
		LocalHosts:   local,
		MaxHosts:     d.MaxHosts,
		AllowPrivate: d.AllowPrivateNetworks,
	}
}

// remoteIMAP — настройки IMAP для внешнего сервера host.
func (s *Server) remoteIMAP(host string) *config.IMAP {
	c := s.cfg.IMAP // папки, тайм-ауты и пул — общие
	d := s.cfg.Discovery
	c.Endpoint = config.Endpoint{
		Host: host, Port: d.IMAP.Port, Security: d.IMAP.Security,
		TLSVerify: d.TLSVerify, PublicOnly: !d.AllowPrivateNetworks,
	}
	c.CAFile = ""
	c.Impersonation = config.Impersonation{}
	return &c
}

// imapCfg — сервер IMAP сессии.
func (s *Server) imapCfg(sess *session.Session) *config.IMAP {
	if sess == nil || sess.MailHost == "" {
		return &s.cfg.IMAP
	}
	return s.remoteIMAP(sess.MailHost)
}

// smtpCfg — сервер SMTP сессии: для внешнего — тот же хост, что и IMAP.
func (s *Server) smtpCfg(sess *session.Session) *config.SMTP {
	if sess == nil || sess.MailHost == "" {
		return &s.cfg.SMTP
	}
	c := s.cfg.SMTP // лимиты, размер письма и save_sent — общие
	d := s.cfg.Discovery
	c.Endpoint = config.Endpoint{
		Host: sess.MailHost, Port: d.SMTP.Port, Security: d.SMTP.Security,
		TLSVerify: d.TLSVerify, PublicOnly: !d.AllowPrivateNetworks,
	}
	c.Auth = "session" // чужой сервер без авторизации письмо не примет
	return &c
}

// remote — сессия на внешнем сервере: смена пароля, фильтры и пресеты
// адресных книг относятся к своему серверу и для неё выключены.
func remote(sess *session.Session) bool { return sess != nil && sess.MailHost != "" }

// loginDial входит в IMAP при обычном входе. Возвращает соединение и хост
// внешнего сервера (пусто — сервер из конфига).
func (s *Server) loginDial(ctx context.Context, addr, user, password string) (*imapclient.Client, string, error) {
	if s.finder == nil {
		c, err := mail.DialIMAP(&s.cfg.IMAP, mail.Creds{Username: user, Password: password})
		return c, "", err
	}
	_, domain, _ := cutAt(addr)
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Discovery.Timeout)
	route, err := s.finder.Find(ctx, domain)
	cancel()
	if err != nil {
		s.log.Info("autodiscover: no server", "domain", domain, "err", err)
		return nil, "", errNoMailServer
	}
	if route.Local {
		c, err := mail.DialIMAP(&s.cfg.IMAP, mail.Creds{Username: user, Password: password})
		return c, "", err
	}
	// На внешнем сервере логин — полный адрес; login.username_format — для своего.
	var lastErr error
	for _, h := range route.Hosts {
		c, err := mail.DialIMAP(s.remoteIMAP(h), mail.Creds{Username: addr, Password: password})
		if err == nil {
			return c, h, nil
		}
		if errors.Is(err, mail.ErrAuth) {
			return nil, h, err // сервер ответил — неверный пароль; другие MX не пробуем
		}
		s.log.Info("autodiscover: imap connect failed", "domain", domain, "host", h, "err", err)
		lastErr = err
	}
	return nil, "", lastErr
}

func cutAt(addr string) (local, domain string, ok bool) {
	for i := len(addr) - 1; i >= 0; i-- {
		if addr[i] == '@' {
			return addr[:i], addr[i+1:], true
		}
	}
	return addr, "", false
}
