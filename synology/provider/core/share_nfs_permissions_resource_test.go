package core_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/synology-community/terraform-provider-synology/synology/provider"
)

// fakeNFSDSM is a DSM stand-in serving login and the NFS SharePrivilege API.
// It keeps each shared folder's rules as the raw JSON DSM would store, so the
// tests check exactly what the provider sends.
type fakeNFSDSM struct {
	t     *testing.T
	mu    sync.Mutex
	rules map[string]string // share name -> rule list JSON
}

func newFakeNFSDSM(t *testing.T, rules map[string]string) (*httptest.Server, *fakeNFSDSM) {
	f := &fakeNFSDSM{t: t, rules: rules}
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	return srv, f
}

func (f *fakeNFSDSM) get(share string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rules[share]
}

func (f *fakeNFSDSM) set(share, rules string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rules[share] = rules
}

func (f *fakeNFSDSM) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if err := req.ParseForm(); err != nil {
		f.t.Errorf("parse form: %v", err)
	}
	call := req.Form.Get("api") + " " + req.Form.Get("method") + " " + req.Form.Get("version")
	reply := func(data string) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"success":true,"data":%s}`, data)
	}
	fail := func(code int) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"success":false,"error":{"code":%d}}`, code)
	}

	if call == "SYNO.API.Auth login 6" || call == "SYNO.API.Auth login 7" {
		reply(`{"sid":"sid","synotoken":"token"}`)
		return
	}
	share := req.Form.Get("share_name")
	f.mu.Lock()
	defer f.mu.Unlock()
	current, ok := f.rules[share]
	switch call {
	case "SYNO.Core.FileServ.NFS.SharePrivilege load 1":
		if !ok {
			fail(2370)
			return
		}
		reply(`{"rule":` + current + `}`)
	case "SYNO.Core.FileServ.NFS.SharePrivilege save 1":
		if !ok {
			fail(2370)
			return
		}
		if req.URL.RawQuery != "" {
			f.t.Errorf("save sent parameters in the URL: %q", req.URL.RawQuery)
		}
		f.rules[share] = req.Form.Get("rule")
		reply(`{}`)
	default:
		f.t.Errorf("unexpected DSM call %q", call)
		fail(103)
	}
}

func fakeNFSProviderFactories() map[string]func() (tfprotov6.ProviderServer, error) {
	return map[string]func() (tfprotov6.ProviderServer, error){
		"synology": providerserver.NewProtocol6WithError(provider.New()()),
	}
}

func nfsConfig(host, rules string) string {
	return fmt.Sprintf(`
provider "synology" {
  host            = %q
  user            = "admin"
  password        = "secret"
  skip_cert_check = true
  session_cache   = { mode = "off" }
}

resource "synology_core_share_nfs_permissions" "media" {
  share = "media"
  rules = %s
}
`, host, rules)
}

// fullRule is the rule DSM stores for a rule that sets only its client.
const fullRule = `{"client":"%s","privilege":"rw","root_squash":"root","async":true,` +
	`"insecure":false,"crossmnt":false,"security_flavor":{"sys":true,"kerberos":false,` +
	`"kerberos_integrity":false,"kerberos_privacy":false}}`

func checkSavedRules(f *fakeNFSDSM, want string) r.TestCheckFunc {
	return func(*terraform.State) error {
		have := f.get("media")
		var haveV, wantV any
		if err := json.Unmarshal([]byte(have), &haveV); err != nil {
			return fmt.Errorf("saved rules are not JSON: %q", have)
		}
		if err := json.Unmarshal([]byte(want), &wantV); err != nil {
			return fmt.Errorf("bad test fixture: %q", want)
		}
		if !reflect.DeepEqual(haveV, wantV) {
			return fmt.Errorf("saved rules\nhave: %s\nwant: %s", have, want)
		}
		return nil
	}
}

func TestShareNFSPermissionsResource(t *testing.T) {
	srv, f := newFakeNFSDSM(t, map[string]string{"media": `[]`})

	minimal := `[
    { client = "192.0.2.0/24" },
    { client = "192.0.2.10", privilege = "ro", root_squash = "all_guest", async = false },
  ]`
	minimalSaved := `[` + fmt.Sprintf(fullRule, "192.0.2.0/24") + `,` +
		`{"client":"192.0.2.10","privilege":"ro","root_squash":"all_guest","async":false,` +
		`"insecure":false,"crossmnt":false,"security_flavor":{"sys":true,"kerberos":false,` +
		`"kerberos_integrity":false,"kerberos_privacy":false}}]`
	updated := `[
    { client = "192.0.2.20", security_flavor = { kerberos = true } },
    { client = "192.0.2.0/24" },
  ]`
	updatedSaved := `[{"client":"192.0.2.20","privilege":"rw","root_squash":"root","async":true,` +
		`"insecure":false,"crossmnt":false,"security_flavor":{"sys":true,"kerberos":true,` +
		`"kerberos_integrity":false,"kerberos_privacy":false}},` + fmt.Sprintf(fullRule, "192.0.2.0/24") + `]`

	// r.UnitTest runs the real Terraform CLI, but against the fake DSM above,
	// so it needs no NAS.
	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: fakeNFSProviderFactories(),
		CheckDestroy:             checkSavedRules(f, `[]`),
		Steps: []r.TestStep{
			{
				// Defaults fill the omitted fields, and the plan after apply is empty.
				Config: nfsConfig(srv.URL, minimal),
				Check: r.ComposeTestCheckFunc(
					checkSavedRules(f, minimalSaved),
					r.TestCheckResourceAttr(
						"synology_core_share_nfs_permissions.media",
						"rules.#",
						"2",
					),
					r.TestCheckResourceAttr(
						"synology_core_share_nfs_permissions.media",
						"rules.0.privilege",
						"rw",
					),
					r.TestCheckResourceAttr(
						"synology_core_share_nfs_permissions.media",
						"rules.1.async",
						"false",
					),
					r.TestCheckResourceAttr(
						"synology_core_share_nfs_permissions.media",
						"rules.1.security_flavor.sys",
						"true",
					),
				),
			},
			{
				// A rule changed in DSM shows up in the plan.
				PreConfig: func() {
					f.set("media", `[`+fmt.Sprintf(fullRule, "192.0.2.0/24")+`]`)
				},
				Config:             nfsConfig(srv.URL, minimal),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				// Applying restores the configured rules.
				Config: nfsConfig(srv.URL, minimal),
				Check:  checkSavedRules(f, minimalSaved),
			},
			{
				// Changing and reordering rules saves the new list in order.
				Config: nfsConfig(srv.URL, updated),
				Check:  checkSavedRules(f, updatedSaved),
			},
			{
				ResourceName:                         "synology_core_share_nfs_permissions.media",
				ImportState:                          true,
				ImportStateId:                        "media",
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "share",
			},
		},
	})
}

func TestShareNFSPermissionsResource_shareRemoved(t *testing.T) {
	srv, f := newFakeNFSDSM(t, map[string]string{"media": `[]`})

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: fakeNFSProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: nfsConfig(srv.URL, `[{ client = "192.0.2.0/24" }]`),
			},
			{
				// Once the shared folder is gone, the plan creates its rules again.
				PreConfig: func() {
					f.mu.Lock()
					delete(f.rules, "media")
					f.mu.Unlock()
				},
				Config:             nfsConfig(srv.URL, `[{ client = "192.0.2.0/24" }]`),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
		},
	})
}
