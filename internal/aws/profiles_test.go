package aws

import (
	"reflect"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	found := map[string]*Profile{}
	cfg := `[default]
region = eu-west-1
login_session = x
[sso-session corp]
region = us-east-1
[profile dev] ; komentarz
sso_session=corp
region=eu-central-1
s3 =
  max_concurrent_requests = 5
[bez-prefiksu]
region = us-west-2`
	if err := parse(strings.NewReader(cfg), true, found); err != nil {
		t.Fatal(err)
	}
	if err := parse(strings.NewReader("[klucze]\naws_access_key_id = x\n[dev]\n"), false, found); err != nil {
		t.Fatal(err)
	}
	want := map[string]*Profile{
		"default": {"default", "eu-west-1", LoginConsole},
		"dev":     {"dev", "eu-central-1", LoginSSO},
		"klucze":  {"klucze", "", LoginNone},
	}
	if !reflect.DeepEqual(found, want) {
		t.Fatalf("got %+v", found)
	}
}
