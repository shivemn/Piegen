package checkout

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// A stand-in for Razorpay's pages, shaped like them: the link page on one
// site embeds checkout from another (so Chrome runs it as a separate,
// cross-origin frame), and checkout opens the demo bank page in a popup.
func fakeRazorpay(t *testing.T) (linkURL string, result func() string) {
	t.Helper()
	var mu sync.Mutex
	got := ""
	checkout := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/v1/checkout/public":
			fmt.Fprint(w, checkoutPage)
		case "/v1/gateway/mocksharp/payment":
			fmt.Fprint(w, bankPage)
		case "/v1/payments/pay_1/callback":
			mu.Lock()
			got = r.URL.Query().Get("success")
			mu.Unlock()
			fmt.Fprint(w, `<p>Payment successful</p>`)
		}
	}))
	t.Cleanup(checkout.Close)
	// The link page is served as 127.0.0.1, checkout as localhost: two sites.
	cURL := strings.Replace(checkout.URL, "127.0.0.1", "localhost", 1)
	link := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<h1>Payment Link</h1><iframe class="razorpay-checkout-frame" width=400 height=600 src="%s/v1/checkout/public?x=1"></iframe>`, cURL)
	}))
	t.Cleanup(link.Close)
	return link.URL, func() string { mu.Lock(); defer mu.Unlock(); return got }
}

const checkoutPage = `<div id=app></div><script>
const app = document.getElementById('app');
function contact() {
  app.innerHTML = '<h3>Contact details</h3><input type=tel placeholder="Mobile number"><button id=c>Continue</button>';
  document.getElementById('c').onclick = () => { if (app.querySelector('input').value.length === 10) options(); };
}
function options() {
  app.innerHTML = '<h3>Payment Options</h3><div class=row><span>UPI</span></div><div class=row id=nb><span>Netbanking</span></div><div id=banks></div><button id=go>Continue</button>';
  let bank = '';
  document.getElementById('nb').onclick = () => {
    const b = document.getElementById('banks');
    b.innerHTML = b.innerHTML ? '' : '<div class=tile id=bob><span>BOB</span></div><div class=tile><span>PNB</span></div>';
    const t = document.getElementById('bob'); if (t) t.onclick = () => { bank = 'BARB'; };
  };
  document.getElementById('go').onclick = () => { if (bank) window.open(location.origin + '/v1/gateway/mocksharp/payment?key_id=rzp_test_x', '_blank'); };
}
contact();
</script>`

const bankPage = `<h3>Welcome to Razorpay Software Private Ltd Bank</h3>This is just a demo bank page.
<form onsubmit="return false"><button data-val=S class=success>Success</button><button data-val=F class=danger>Failure</button></form>
<script>document.forms[0].onclick = e => { if (e.target.nodeName === 'BUTTON')
  location.href = '/v1/payments/pay_1/callback?success=' + e.target.getAttribute('data-val'); };</script>`

func TestPayerWorksThroughCheckout(t *testing.T) {
	p := &Payer{}
	if testing.Verbose() {
		p.Log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	if _, err := p.chrome(); err != nil {
		t.Skip(err)
	}
	if _, err := net.LookupHost("localhost"); err != nil {
		t.Skip("no localhost")
	}
	for _, tc := range []struct{ vpa, want string }{{"success@razorpay", "S"}, {"failure@razorpay", "F"}} {
		t.Run(tc.want, func(t *testing.T) {
			link, result := fakeRazorpay(t)
			// Allow a cold browser profile and local test server to start under
			// CI load. This test still requires an actual bank callback.
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			if err := p.Pay(ctx, link, tc.vpa); err != nil {
				t.Fatal(err)
			}
			if got := result(); got != tc.want {
				t.Fatalf("bank page answered %q, want %q", got, tc.want)
			}
		})
	}
}
