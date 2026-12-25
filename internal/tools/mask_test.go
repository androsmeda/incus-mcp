package tools

import (
	"encoding/json"
	"strings"
	"testing"
)

const fakeSecret = "fake-value-7f3a"

func masked(t *testing.T, doc string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(strings.ReplaceAll(doc, "SECRET", fakeSecret)), &v); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(maskAny(v))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestMaskAnyHidesSecrets(t *testing.T) {
	for _, doc := range []string{
		`{"config": {"cloud-init.user-data": "#cloud-config\npassword: SECRET"}}`,
		`{"config": {"user.vendor-data": "SECRET"}}`,
		`{"config": {"acme.provider.environment": "API=SECRET"}}`,
		`{"config": {"acme.eab.hmac": "SECRET", "storage.linstor.client_key": "SECRET", "instances.tpm.platform_key": "SECRET"}}`,
		`{"config": {"environment.DB_PASS": "SECRET", "environment.ENCRYPTION_KEY": "SECRET", "environment.WIFI_PSK": "SECRET"}}`,
		`{"config": {"environment.DATABASE_URL": "postgres://app:SECRET@db/x", "core.proxy_http": "http://u:SECRET@proxy:3128"}}`,
		`{"secrets": ["SECRET", "SECRET"]}`,
		`{"class": "websocket", "metadata": {"command": ["id"], "fds": {"0": "SECRET", "control": "SECRET"}}}`,
		`{"class": "websocket", "metadata": {"control": "SECRET", "fs": "SECRET"}}`,
		`[{"type": "operation", "metadata": {"class": "websocket", "metadata": {"fds": {"0": "SECRET"}}}}]`,
	} {
		if out := masked(t, doc); strings.Contains(out, fakeSecret) || !strings.Contains(out, "hidden") {
			t.Errorf("%s gave %s", doc, out)
		}
	}
}

func TestMaskAnyLeavesOrdinaryData(t *testing.T) {
	for _, doc := range []string{
		`{"class":"websocket","metadata":{"command":["id"],"fds":{},"interactive":false}}`,
		`{"class":"task","metadata":{"fingerprint":"abc","fs":"ext4"}}`,
		`{"config":{"core.https_allowed_credentials":"true","environment.TZ":"UTC","image.os":"Debian","limits.cpu":"2","loki.api.url":"https://loki.example/x","volatile.eth0.hwaddr":"00:16:3e:00:00:01"}}`,
		`{"config":{"core.trust_password":""},"keys":["a"],"public":true}`,
	} {
		if out := masked(t, doc); out != doc {
			t.Errorf("%s became %s", doc, out)
		}
	}
}

func TestMaskedDiffHidesURLPasswords(t *testing.T) {
	d := maskedDiff(map[string]string{"core.proxy_http": "http://u:old-fake@p"}, map[string]string{"core.proxy_http": "http://u:new-fake@p", "user.user-data": "x: fake"})
	if b, _ := json.Marshal(d); strings.Contains(string(b), "fake") {
		t.Fatalf("diff: %s", b)
	}
}
