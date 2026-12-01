package discover

import (
	"context"
	"errors"
	"net"
	"reflect"
	"testing"
)

type fakeDNS struct {
	mx  map[string][]*net.MX
	ips map[string][]string
}

func (f fakeDNS) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	if mx, ok := f.mx[name]; ok {
		return mx, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
}

func (f fakeDNS) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	var out []net.IPAddr
	for _, s := range f.ips[host] {
		out = append(out, net.IPAddr{IP: net.ParseIP(s)})
	}
	if len(out) == 0 {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return out, nil
}

func finder(dns fakeDNS) *Finder {
	return &Finder{
		Resolver:   dns,
		LocalHosts: []string{"mail.panel.example", "127.0.0.1"},
		LocalAddrs: func() []net.IP { return []net.IP{net.ParseIP("203.0.113.10"), net.ParseIP("127.0.0.1")} },
	}
}

func TestFind(t *testing.T) {
	dns := fakeDNS{
		mx: map[string][]*net.MX{
			"c1.uz":       {{Host: "mx2.c1.uz.", Pref: 20}, {Host: "MX1.c1.uz.", Pref: 10}, {Host: "mx1.c1.uz.", Pref: 30}},
			"hosted.uz":   {{Host: "mail.panel.example.", Pref: 10}},
			"byip.uz":     {{Host: "mx.byip.uz.", Pref: 10}},
			"nomail.uz":   {{Host: ".", Pref: 0}},
			"internal.uz": {{Host: "mx.internal.uz.", Pref: 10}},
		},
		ips: map[string][]string{
			"mx1.c1.uz":          {"198.51.100.1"},
			"mx2.c1.uz":          {"198.51.100.2"},
			"mx.byip.uz":         {"203.0.113.10"},
			"implicit.uz":        {"198.51.100.7"},
			"mx.internal.uz":     {"10.0.0.5"},
			"mail.panel.example": {"203.0.113.10"},
		},
	}
	f := finder(dns)
	ctx := context.Background()

	cases := []struct {
		domain string
		want   Route
		err    error
	}{
		{"c1.uz", Route{Hosts: []string{"mx1.c1.uz", "mx2.c1.uz"}}, nil},
		{"C1.UZ", Route{Hosts: []string{"mx1.c1.uz", "mx2.c1.uz"}}, nil},
		{"hosted.uz", Route{Local: true}, nil},                      // MX — имя своего сервера
		{"byip.uz", Route{Local: true}, nil},                        // MX — адрес этой машины
		{"implicit.uz", Route{Hosts: []string{"implicit.uz"}}, nil}, // без MX — сам домен
		{"nomail.uz", Route{}, ErrNoMail},
		{"missing.uz", Route{}, ErrNoMail},
		{"internal.uz", Route{}, ErrPrivate},
	}
	for _, c := range cases {
		got, err := f.Find(ctx, c.domain)
		if c.err != nil {
			if !errors.Is(err, c.err) {
				t.Errorf("%s: err = %v, want %v", c.domain, err, c.err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v, %v; want %+v", c.domain, got, err, c.want)
		}
	}

	f.LocalDomains = []string{"c1.uz"}
	if got, _ := f.Find(ctx, "c1.uz"); !got.Local {
		t.Errorf("local_domains: got %+v", got)
	}
	f.AllowPrivate = true
	if got, err := f.Find(ctx, "internal.uz"); err != nil || len(got.Hosts) != 1 {
		t.Errorf("allow private: got %+v, %v", got, err)
	}
	f.MaxHosts = 1
	f.LocalDomains = nil
	if got, _ := f.Find(ctx, "c1.uz"); !reflect.DeepEqual(got.Hosts, []string{"mx1.c1.uz"}) {
		t.Errorf("max_hosts: got %+v", got)
	}
}
