package provisioner

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.msng.to/teekennedy/k8s-homelab/invites/api"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func newLLDAPServer(t *testing.T, graphQL http.HandlerFunc) (client *LLDAP, logins *int) {
	t.Helper()
	logins = new(int)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /auth/simple/login", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["username"] != "admin" || body["password"] != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		*logins++
		_, _ = w.Write([]byte(`{"token":"t"}`))
	})
	mux.HandleFunc("POST /api/graphql", graphQL)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return NewLLDAP(server.URL+"/", "admin", "secret"), logins
}

func TestLLDAPReadsUsers(t *testing.T) {
	client, logins := newLLDAPServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer t" {
			t.Error("missing token")
		}
		_, _ = w.Write([]byte(`{"data":{"users":[{"id":"bob","uuid":"u","email":"b@x.co","displayName":"Bob","groups":[{"displayName":"g"}]}]}}`))
	})
	for range 2 {
		users, err := client.Users(t.Context())
		if err != nil || len(users) != 1 || users[0].ID != "bob" || users[0].UUID != "u" || users[0].Groups[0] != "g" {
			t.Errorf("got %+v, %v", users, err)
		}
	}
	if *logins != 1 {
		t.Errorf("signed in %d times", *logins)
	}
}

func TestLLDAPSignsInAgain(t *testing.T) {
	calls := 0
	client, logins := newLLDAPServer(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 2 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":{"groups":[]}}`))
	})
	for range 2 {
		if _, err := client.Groups(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if *logins != 2 {
		t.Errorf("signed in %d times", *logins)
	}
}

// TestLLDAPErrors checks that only GraphQL errors count as rejections. After
// anything else, the change may have been made.
func TestLLDAPErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		status   int
		body     string
		rejected bool
	}{
		"GraphQL error with HTTP 200": {200, `{"data":null,"errors":[{"message":"no"}]}`, true},
		"no data":                     {200, `{}`, false},
		"not JSON":                    {200, `<html>`, false},
		"server error":                {500, `{"errors":[{"message":"no"}]}`, false},
		"unauthorized":                {401, ``, false},
	} {
		t.Run(name, func(t *testing.T) {
			client, _ := newLLDAPServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			err := client.CreateUser(t.Context(), User{ID: "alice"})
			var rejected *RejectedError
			if err == nil || errors.As(err, &rejected) != tc.rejected {
				t.Errorf("got %v, want rejected = %v", err, tc.rejected)
			}
		})
	}
}

func TestLLDAPSendsValuesAsVariables(t *testing.T) {
	client, _ := newLLDAPServer(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query     string
			Variables map[string]map[string]string
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if strings.Contains(body.Query, "O'Brien") || body.Variables["user"]["displayName"] != "O'Brien" {
			t.Errorf("got %+v", body)
		}
		_, _ = w.Write([]byte(`{"data":{"createUser":{"id":"alice"}}}`))
	})
	if err := client.CreateUser(t.Context(), User{ID: "alice", DisplayName: "O'Brien"}); err != nil {
		t.Error(err)
	}
}

func newKube(objects ...runtime.Object) (*Kube, *fake.Clientset) {
	client := fake.NewClientset(objects...)
	return &Kube{Client: client, Namespace: "ns", ConfigMap: "users", JobPrefix: "lldap-bootstrap"}, client
}

func configMap(data map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "ns", Name: "users", ResourceVersion: "1", Labels: map[string]string{"keep": "me"},
		},
		Data: data,
	}
}

func TestKubeSaves(t *testing.T) {
	kube, client := newKube(configMap(map[string]string{usersKey: "", ledgerKey: "{}"}))
	s, err := kube.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddUser(User{ID: "alice"}); err != nil {
		t.Fatal(err)
	}
	if err := kube.Save(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	cm, err := client.CoreV1().ConfigMaps("ns").Get(t.Context(), "users", metav1.GetOptions{})
	if err != nil || cm.Labels["keep"] != "me" || !strings.Contains(cm.Data[usersKey], "alice") {
		t.Errorf("got %+v, %v", cm, err)
	}
}

func TestKubeDetectsConflicts(t *testing.T) {
	kube, client := newKube(configMap(map[string]string{usersKey: "", ledgerKey: "{}"}))
	s, err := kube.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stale := *s
	stale.Version = "0"
	if err := kube.Save(t.Context(), &stale); !errors.Is(err, ErrConflict) {
		t.Errorf("changed before saving: got %v", err)
	}
	client.PrependReactor("update", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, "users", errors.New("changed"))
	})
	if err := kube.Save(t.Context(), s); !errors.Is(err, ErrConflict) {
		t.Errorf("changed while saving: got %v", err)
	}
}

// TestKubeRequiresBothFiles checks that missing data is an error. Treating a
// missing ledger as empty would let used invites work again.
func TestKubeRequiresBothFiles(t *testing.T) {
	for _, data := range []map[string]string{
		nil,
		{usersKey: ""},
		{ledgerKey: "{}"},
		{usersKey: "", ledgerKey: " "},
		{usersKey: "{", ledgerKey: "{}"},
		{usersKey: `{"email":"no-id@example.com"}`, ledgerKey: "{}"},
	} {
		kube, _ := newKube(configMap(data))
		if _, err := kube.Load(t.Context()); err == nil {
			t.Errorf("accepted %v", data)
		}
	}
	kube, _ := newKube()
	if _, err := kube.Load(t.Context()); err == nil {
		t.Error("accepted a missing ConfigMap")
	}
}

func TestBootstrapActive(t *testing.T) {
	job := func(name string, conditions ...batchv1.JobConditionType) *batchv1.Job {
		j := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: name}}
		for _, c := range conditions {
			j.Status.Conditions = append(j.Status.Conditions, batchv1.JobCondition{Type: c, Status: corev1.ConditionTrue})
		}
		return j
	}
	for name, tc := range map[string]struct {
		job  *batchv1.Job
		want bool
	}{
		"not started":   {job("lldap-bootstrap"), true},
		"manual run":    {job("lldap-bootstrap-manual-run-1"), true},
		"suspended":     {job("lldap-bootstrap", batchv1.JobSuspended), true},
		"complete":      {job("lldap-bootstrap", batchv1.JobComplete), false},
		"failed":        {job("lldap-bootstrap", batchv1.JobFailed), false},
		"unrelated job": {job("authelia-oidc-jwks"), false},
	} {
		kube, _ := newKube(tc.job)
		if got, err := kube.BootstrapActive(t.Context()); err != nil || got != tc.want {
			t.Errorf("%s: got %v, %v", name, got, err)
		}
	}
}

// newHandler returns a function that posts to the provisioner's API, and a
// valid redeem request.
func newHandler(t *testing.T, f *fixture) (post func(path, body string) (int, string), valid string) {
	t.Helper()
	server := httptest.NewServer(f.Handler(time.Second))
	t.Cleanup(server.Close)
	post = func(path, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var out struct{ Code, Message string }
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out.Code
	}
	encoded, err := json.Marshal(f.request())
	if err != nil {
		t.Fatal(err)
	}
	return post, string(encoded)
}

func TestHandlerRejectsBadRequests(t *testing.T) {
	f := newFixture(t)
	post, valid := newHandler(t, f)
	for name, body := range map[string]string{
		"unknown field": strings.Replace(valid, "{", `{"admin":true,`, 1),
		"trailing data": valid + "{}",
		"too large":     `{"token":"` + strings.Repeat("a", maxRequest) + `"}`,
		"not JSON":      "x",
	} {
		if status, code := post("/v1/redeem", body); status != http.StatusUnprocessableEntity || code != api.CodeInvalidInvite {
			t.Errorf("%s: got %d %s", name, status, code)
		}
	}
	f.wantNothingSaved()
	for _, path := range []string{"/v1/users", "/v1/config"} {
		if status, _ := post(path, "{}"); status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
			t.Errorf("POST %s: got %d", path, status)
		}
	}
}

func TestHandlerRedeems(t *testing.T) {
	f := newFixture(t)
	post, valid := newHandler(t, f)
	f.dir.before = func(string) error { return errors.New("secret detail") }
	if status, code := post("/v1/redeem", valid); status != http.StatusServiceUnavailable || code != api.CodeUnavailable {
		t.Errorf("internal error: got %d %s", status, code)
	}
	f.dir.before = nil
	if status, _ := post("/v1/redeem", valid); status != http.StatusOK {
		t.Errorf("valid request: got %d", status)
	}
}

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	extra := filepath.Join(dir, "names")
	valid := `{"reservedNames":["a"],"reservedNamesFile":"` + extra + `","lldapUrl":"x","namespace":"x","configMap":"x","jobPrefix":"x"}`
	c, err := LoadConfig(write("config.json", valid))
	if err != nil {
		t.Fatal(err)
	}
	if names, err := c.Reserved(); err != nil || len(names) != 1 {
		t.Errorf("without the extra file: got %v, %v", names, err)
	}
	write("names", "b\nc\n")
	if names, err := c.Reserved(); err != nil || strings.Join(names, " ") != "a b c" {
		t.Errorf("with the extra file: got %v, %v", names, err)
	}
	c.ReservedNamesFile = dir
	if _, err := c.Reserved(); err == nil {
		t.Error("an unreadable file must be an error, or its names wouldn't be reserved")
	}
	for name, content := range map[string]string{
		"typo":          strings.Replace(valid, "{", `{"reservedName":[],`, 1),
		"no names":      strings.Replace(valid, `["a"]`, `[]`, 1),
		"no LLDAP":      strings.Replace(valid, `"lldapUrl":"x"`, `"lldapUrl":""`, 1),
		"not an object": `[]`,
	} {
		if _, err := LoadConfig(write("bad.json", content)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
