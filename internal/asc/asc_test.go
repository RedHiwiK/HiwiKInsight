package asc

import (
	"bytes"
	"compress/gzip"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RedHiwiK/HiwiKInsight/internal/store"
)

const sampleReport = "Provider\tProvider Country\tSKU\tDeveloper\tTitle\tVersion\tProduct Type Identifier\tUnits\tDeveloper Proceeds\tBegin Date\tEnd Date\tCustomer Currency\tCountry Code\tCurrency of Proceeds\tApple Identifier\tCustomer Price\tPromo Code\tParent Identifier\tSubscription\tPeriod\n" +
	"APPLE\tUS\tcom.example.pawprint\tExample\tPawprint\t2.4.4\t1F\t12\t0\t09/20/2026\t09/20/2026\tCNY\tCN\tCNY\t1234567890\t0\t\t\t\t\n" +
	"APPLE\tUS\tpro.lifetime\tExample\tPro\t\tIA1\t2\t15.30\t09/20/2026\t09/20/2026\tCNY\tCN\tCNY\t111\t18\t\tcom.example.pawprint\t\t\n" +
	"APPLE\tUS\tpro.monthly\tExample\tPro\t\tIAY\t-1\t1.49\t09/20/2026\t09/20/2026\tUSD\tUS\tUSD\t222\t1.99\t\tcom.example.trailmark\tRenewal\t1 Month\n"

func gz(s string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	w.Write([]byte(s))
	w.Close()
	return b.Bytes()
}

func TestParseSales(t *testing.T) {
	rows, err := ParseSales(gz(sampleReport))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d", len(rows))
	}
	if rows[0].Units != 12 || Category(rows[0].ProductType) != "download" {
		t.Errorf("download row = %+v", rows[0])
	}
	if rows[1].ParentSKU != "com.example.pawprint" || rows[1].ProceedsPerUnit != 15.3 || Category(rows[1].ProductType) != "iap" {
		t.Errorf("iap row = %+v", rows[1])
	}
	if rows[2].Units != -1 || rows[2].Subscription != "Renewal" || Category(rows[2].ProductType) != "subscription" {
		t.Errorf("refund row = %+v", rows[2])
	}
}

func TestCategory(t *testing.T) {
	for pt, want := range map[string]string{"1": "download", "1F": "download", "3": "redownload", "7F": "update",
		"IAY": "subscription", "IAY-M": "subscription", "IA1": "iap", "IA9-M": "iap", "XYZ": "other"} {
		if got := Category(pt); got != want {
			t.Errorf("Category(%s) = %s, want %s", pt, got, want)
		}
	}
}

// Uses a test server to check that the JWT verifies with the public key, sales reports send a gzip Accept header, 404 maps to ErrNotFound and 410 maps to ErrGone
func TestClientRequests(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	path := filepath.Join(t.TempDir(), "AuthKey.p8")
	os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		parts := strings.Split(tok, ".")
		if len(parts) != 3 {
			http.Error(w, "bad token", 401)
			return
		}
		sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
		sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if len(sig) != 64 || !ecdsa.Verify(&key.PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			http.Error(w, "bad signature", 401)
			return
		}
		claims, _ := base64.RawURLEncoding.DecodeString(parts[1])
		var c map[string]any
		json.Unmarshal(claims, &c)
		if c["aud"] != "appstoreconnect-v1" || c["iss"] != "issuer" {
			http.Error(w, "bad claims", 401)
			return
		}
		switch {
		case r.URL.Path == "/v1/salesReports" && r.URL.Query().Get("filter[reportDate]") == "2026-09-20":
			if r.Header.Get("Accept") != "application/a-gzip" || r.URL.Query().Get("filter[vendorNumber]") != "123" {
				http.Error(w, "bad request", 406)
				return
			}
			w.Write(gz(sampleReport))
		case r.URL.Path == "/v1/salesReports" && r.URL.Query().Get("filter[reportDate]") == "2024-01":
			http.Error(w, `{"errors":[{"status":"410","code":"GONE_ERROR"}]}`, http.StatusGone)
		case r.URL.Path == "/v1/salesReports":
			http.NotFound(w, r)
		default:
			http.Error(w, "unexpected", 500)
		}
	}))
	defer srv.Close()

	c, err := NewClient(Config{KeyID: "KID", IssuerID: "issuer", KeyPath: path, VendorNumber: "123"})
	if err != nil {
		t.Fatal(err)
	}
	c.base = srv.URL
	rows, err := c.Sales("DAILY", "2026-09-20")
	if err != nil || len(rows) != 3 {
		t.Fatalf("Sales = %d rows, %v", len(rows), err)
	}
	if _, err := c.Sales("DAILY", "2026-09-21"); err != ErrNotFound {
		t.Errorf("missing day err = %v, want ErrNotFound", err)
	}
	if _, err := c.Sales("MONTHLY", "2024-01"); err != ErrGone {
		t.Errorf("expired month err = %v, want ErrGone", err)
	}
}

func TestAggregateFunnel(t *testing.T) {
	disc := "Date\tApp Name\tApp Apple Identifier\tEvent\tPage Type\tSource Type\tEngagement Type\tDevice\tPlatform Version\tTerritory\tCounts\tUnique Counts\n" +
		"2026-09-22\tA\t1\tImpression\tProduct page\tApp Store search\t\tiPhone\tiOS 26\tCN\t10\t8\n" +
		"2026-09-22\tA\t1\tImpression\tProduct page\tApp Store search\t\tiPad\tiOS 26\tCN\t5\t4\n" +
		"2026-09-22\tA\t1\tPage view\tProduct page\tApp Store search\t\tiPhone\tiOS 26\tCN\t3\t2\n" +
		"2026-09-22\tA\t1\tTap\tProduct page\tApp Store browse\t\tiPhone\tiOS 26\tCN\t7\t7\n" +
		"2026-09-22\tA\t1\tImpression\tProduct page\tInstitutional purchase\t\tiPhone\tiOS 26\tUS\t1\t1\n"
	rows, err := ParseTSV(gz(disc))
	if err != nil {
		t.Fatal(err)
	}
	agg := AggregateFunnel(ReportDiscovery, rows)
	cn := agg[FunnelKey{"2026-09-22", "1", "search", "CN"}]
	if cn == nil || cn.Impressions != 15 || cn.ImpressionsUnique != 12 || cn.PageViews != 3 || cn.PageViewsUnique != 2 {
		t.Errorf("search/CN = %+v", cn)
	}
	if us := agg[FunnelKey{"2026-09-22", "1", "other", "US"}]; us == nil || us.Impressions != 1 {
		t.Errorf("other/US = %+v", us)
	}
	// Taps are not counted in any column
	if b := agg[FunnelKey{"2026-09-22", "1", "browse", "CN"}]; b != nil && (b.Impressions != 0 || b.PageViews != 0) {
		t.Errorf("tap counted: %+v", b)
	}

	dl := "Date\tApp Name\tApp Apple Identifier\tDownload Type\tApp Version\tDevice\tPlatform Version\tSource Type\tPage Type\tPre-Order\tTerritory\tCounts\n" +
		"2026-09-22\tA\t1\tFirst-time download\t2.4.4\tiPhone\tiOS 26\tApp Store search\t\t\tCN\t6\n" +
		"2026-09-22\tA\t1\tRedownload\t2.4.4\tiPhone\tiOS 26\tApp Store search\t\t\tCN\t2\n" +
		"2026-09-22\tA\t1\tAuto-update\t2.4.4\tiPhone\tiOS 26\tApp Store search\t\t\tCN\t44\n"
	rows, err = ParseTSV([]byte(dl))
	if err != nil {
		t.Fatal(err)
	}
	d := AggregateFunnel(ReportDownloads, rows)[FunnelKey{"2026-09-22", "1", "search", "CN"}]
	if d == nil || d.FirstDownloads != 6 || d.Redownloads != 2 {
		t.Errorf("downloads = %+v", d)
	}
}

func TestSyncAnalyticsIncomplete(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	disc := "Date\tApp Name\tApp Apple Identifier\tEvent\tPage Type\tSource Type\tEngagement Type\tDevice\tPlatform Version\tTerritory\tCounts\tUnique Counts\n" +
		"2026-09-22\tPartial\t2\tImpression\tProduct page\tApp Store search\t\tiPhone\tiOS 26\tCN\t10\t8\n"

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/apps":
			w.Write([]byte(`{"data":[` +
				`{"id":"1","attributes":{"bundleId":"com.example.ok","sku":"OK","name":"OK"}},` +
				`{"id":"2","attributes":{"bundleId":"com.example.partial","sku":"PARTIAL","name":"Partial"}},` +
				`{"id":"3","attributes":{"bundleId":"com.example.fail","sku":"FAIL","name":"Fail"}}` +
				`]}`))
		case r.Method == "GET" && r.URL.Path == "/v1/apps/1/analyticsReportRequests":
			w.Write([]byte(`{"data":[` +
				`{"id":"req-1","attributes":{"accessType":"ONGOING","stoppedDueToInactivity":false}},` +
				`{"id":"req-1s","attributes":{"accessType":"ONE_TIME_SNAPSHOT","stoppedDueToInactivity":false}}` +
				`]}`))
		case r.Method == "GET" && r.URL.Path == "/v1/apps/2/analyticsReportRequests":
			w.Write([]byte(`{"data":[{"id":"req-2","attributes":{"accessType":"ONGOING","stoppedDueToInactivity":false}}]}`))
		case r.Method == "GET" && r.URL.Path == "/v1/apps/3/analyticsReportRequests":
			http.Error(w, `{"errors":[{"code":"INTERNAL_ERROR"}]}`, http.StatusInternalServerError)
		case r.Method == "POST" && r.URL.Path == "/v1/analyticsReportRequests":
			http.Error(w, `{"errors":[{"code":"FORBIDDEN"}]}`, http.StatusForbidden)
		case r.Method == "GET" && (r.URL.Path == "/v1/analyticsReportRequests/req-1/reports" || r.URL.Path == "/v1/analyticsReportRequests/req-1s/reports"):
			w.Write([]byte(`{"data":[]}`))
		case r.Method == "GET" && r.URL.Path == "/v1/analyticsReportRequests/req-2/reports":
			w.Write([]byte(`{"data":[{"id":"rep-2","attributes":{"name":"` + ReportDiscovery + `"}}]}`))
		case r.Method == "GET" && r.URL.Path == "/v1/analyticsReports/rep-2/instances":
			w.Write([]byte(`{"data":[{"id":"inst-2","attributes":{"processingDate":"2026-09-22"}}]}`))
		case r.Method == "GET" && r.URL.Path == "/v1/analyticsReportInstances/inst-2/segments":
			w.Write([]byte(`{"data":[{"attributes":{"url":"` + srv.URL + `/seg/inst-2"}}]}`))
		case r.Method == "GET" && r.URL.Path == "/seg/inst-2":
			w.Write(gz(disc))
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	c := &Client{cfg: Config{KeyID: "KID", IssuerID: "issuer"}, key: key, http: srv.Client(), base: srv.URL}
	n, err := NewSyncer(c, st, nil).SyncAnalytics()
	if n != 1 {
		t.Fatalf("instances = %d, want 1 (err: %v)", n, err)
	}
	if err == nil {
		t.Fatal("SyncAnalytics error = nil, want incomplete sync error")
	}
	msg := err.Error()
	for _, want := range []string{"2 of 3 apps failed", "com.example.partial", "create ONE_TIME_SNAPSHOT request", "com.example.fail"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q missing %q", msg, want)
		}
	}
	if strings.Contains(msg, "com.example.ok") {
		t.Errorf("error %q unexpectedly mentions healthy app", msg)
	}
	done, err := st.AnalyticsInstanceIDs()
	if err != nil || !done["inst-2"] {
		t.Fatalf("stored instances = %+v, err = %v", done, err)
	}
}
