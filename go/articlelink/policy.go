// Package articlelink classifies external targets before article extraction.
package articlelink

import (
	"net/url"
	"strings"
)

func HostIs(host, domain string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	return host == domain || strings.HasSuffix(host, "."+domain)
}

func Telegram(host string) bool {
	return HostIs(host, "t.me") || HostIs(host, "telegram.me") || HostIs(host, "telegram.dog")
}

func Eligible(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if Telegram(h) {
		return false
	}
	for _, domain := range []string{
		"x.com", "twitter.com", "facebook.com", "fb.com", "instagram.com", "threads.net", "threads.com", "tiktok.com", "vk.com", "ok.ru", "youtube.com", "youtu.be", "linkedin.com", "bsky.app", "pinterest.com",
		"wa.me", "whatsapp.com", "viber.com", "messenger.com", "discord.gg", "discord.com", "signal.me",
		"goo.gl", "maps.apple.com", "2gis.ru", "2gis.com", "waze.com", "openstreetmap.org", "maps.app", "maps.me", "maps.yandex.ru", "maps.yandex.com",
		"play.google.com", "apps.apple.com", "itunes.apple.com", "appgallery.huawei.com", "forms.gle", "forms.google.com", "typeform.com", "surveymonkey.com", "forms.office.com",
		"wolt.com", "glovoapp.com", "ubereats.com", "doordash.com", "booking.com", "airbnb.com", "airbnb.rs", "agoda.com", "hotels.com", "rentalcars.com", "rentacar.com", "4zida.rs", "nekretnine.rs", "cityexpert.rs", "halooglasi.com",
		"amazon.com", "aliexpress.com", "temu.com", "shopify.com", "myshopify.com", "etsy.com", "ebay.com",
		"bit.ly", "tinyurl.com", "t.co", "ow.ly", "is.gd", "shorturl.at", "rb.gy", "cutt.ly", "clck.ru", "vk.cc", "linktr.ee", "lnkd.in", "buff.ly", "rebrand.ly", "taplink.cc",
	} {
		if HostIs(h, domain) {
			return false
		}
	}
	path := strings.Trim(strings.ToLower(u.Path), "/")
	first, _, _ := strings.Cut(path, "/")
	switch first {
	case "search", "maps", "directions", "forms", "booking", "book", "reserve", "rent", "rentals", "rental", "shop", "store", "products", "product", "cart", "checkout", "promo", "promotions", "order", "menu", "offers", "coupons":
		return false
	}
	if h == "google.com" || h == "www.google.com" || h == "www.google.ru" || h == "www.google.rs" || h == "google.ru" || h == "google.rs" || h == "bing.com" || h == "www.bing.com" || h == "duckduckgo.com" {
		return false
	}
	for _, prefix := range []string{"maps.", "shop.", "store.", "promo.", "booking.", "rent.", "rental.", "forms."} {
		if strings.HasPrefix(h, prefix) {
			return false
		}
	}
	return true
}
