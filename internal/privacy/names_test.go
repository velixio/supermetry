package privacy

import (
	"net/url"
	"strings"
	"testing"
)

func TestNamesPerson(t *testing.T) {
	for want, names := range map[Person][]string{
		EmailAddress: {
			"jane@example.com", "jane+shop@example.com", "JANE.DOE@EXAMPLE.CO.UK", "mailto:jane@example.com", "newsletter-jane@example.com-may", "jane@localhost", "jane@[10.0.0.1]",
			"jane%40example.com", "jane%2Bshop%40example.com", "jane%2540example.com", "jane%252540example.com", "100% jane%40example.com", "jane&#64;example.com", "jane&commat;example.com",
			"jane＠example.com", "jane﹫example.com", "jane%EF%BC%A0example.com", "ja\u200bne\u2060@\u200bexample.com",
			"иван@пример.рф", "用户@例子.公司", "محمد@مثال.إختبار", "राम@उदाहरण.भारत", url.QueryEscape("иван@пример.рф"),
			"jane%" + strings.Repeat("25", 6) + "40example.com",
			// With a long number as well, which is found before the address is decoded.
			"/orders/12345678/jane@example.com", "/orders/12345678/jane%40example.com", "/orders/12345678/jane%2540example.com", "12345678@example.com",
		},
		LongNumber: {
			"1234567", "order 1234567", "order_1234567_paid", "customer12345678", "%31%32%33%34%35%36%37", "100%1234567", "/product/12345678", "/product/%31%32%33%34%35%36%37/reviews",
			"+49 30 1234567", "+1 (555) 123-4567", "555.123.4567", "555 – 123 – 4567", "4111 1111 1111 1111", "192.168.100.24",
			"cust_123_456_789", "cust_123_456_2026", "+49_170_123_45_67", "123,456,789", "ref:123:456:789", "170+123+4567+89",
			"١٢٣٤٥٦٧", "۱۲۳۴۵۶۷", "१२३४५६७", "１２３４５６７", "𝟏𝟐𝟑𝟒𝟓𝟔𝟕", url.QueryEscape("१२३४५६७"), "12\u200b34\u200b567",
			"550e8400-e29b-41d4-a716-446655440000", "born 19840115", "20261399", "2026-12-26 555 123 456",
		},
		NoPerson: {
			"", "purchase", "Sign up", "spring_sale", "sale @ 5", "@supermetry", "shop/@supermetry", "a@", "100%", "50%-off", "50%25-off", "Tom & Jerry", "Übergröße", "春の特売", "распродажа",
			"2026_12_24", "2026-12-24", "1.2.3", "123456", "order 123456", "sale-20261226", "sale 2026-12-26", "26.12.2026", "12/26/2026", "2026-12-26 v12", "٢٠٢٦١٢٢٦", "2025-2026", "v1.20.300", "300x250_728x90", "banner_300_250_2026", "q4 2026 b2c",
		},
	} {
		for _, name := range names {
			if got := NamesPerson(name); got != want {
				t.Errorf("%q is %d, want %d", name, got, want)
			}
		}
	}
}
