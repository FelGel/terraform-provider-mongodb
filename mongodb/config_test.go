package mongodb

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// TestBuildCredential covers the auth credential assembled from the provider
// config across the supported mechanisms. It exercises the construction logic
// only (no live connection), which is the coverage available for mechanisms
// that CI cannot exercise against community mongo (X.509/AWS/OIDC).
func TestBuildCredential(t *testing.T) {
	cases := []struct {
		name        string
		cfg         ClientConfig
		wantOK      bool
		wantMech    string
		wantUser    string
		wantPass    string
		wantPassSet bool
		wantSource  string
		wantProps   map[string]string
	}{
		{
			name:   "no mechanism and no credentials leaves connection unauthenticated",
			cfg:    ClientConfig{DB: "admin"},
			wantOK: false,
		},
		{
			name:        "username and password with no mechanism (SCRAM negotiated)",
			cfg:         ClientConfig{DB: "admin", Username: "root", Password: "secret"},
			wantOK:      true,
			wantUser:    "root",
			wantPass:    "secret",
			wantPassSet: true,
			wantSource:  "admin",
		},
		{
			name:        "explicit SCRAM-SHA-256 mechanism",
			cfg:         ClientConfig{DB: "admin", Username: "root", Password: "secret", AuthMechanism: "SCRAM-SHA-256"},
			wantOK:      true,
			wantMech:    "SCRAM-SHA-256",
			wantUser:    "root",
			wantPass:    "secret",
			wantPassSet: true,
			wantSource:  "admin",
		},
		{
			name:       "MONGODB-X509 authenticates with no password",
			cfg:        ClientConfig{DB: "$external", AuthMechanism: "MONGODB-X509"},
			wantOK:     true,
			wantMech:   "MONGODB-X509",
			wantSource: "$external",
		},
		{
			name: "MONGODB-OIDC with mechanism properties and no password",
			cfg: ClientConfig{
				DB:            "$external",
				AuthMechanism: "MONGODB-OIDC",
				AuthMechanismProperties: map[string]string{
					"ENVIRONMENT":    "gcp",
					"TOKEN_RESOURCE": "https://mongodb.example",
				},
			},
			wantOK:     true,
			wantMech:   "MONGODB-OIDC",
			wantSource: "$external",
			wantProps: map[string]string{
				"ENVIRONMENT":    "gcp",
				"TOKEN_RESOURCE": "https://mongodb.example",
			},
		},
		{
			name:       "MONGODB-AWS with only a username (access key id)",
			cfg:        ClientConfig{DB: "$external", AuthMechanism: "MONGODB-AWS", Username: "AKIAEXAMPLE"},
			wantOK:     true,
			wantMech:   "MONGODB-AWS",
			wantUser:   "AKIAEXAMPLE",
			wantSource: "$external",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.cfg
			cred, ok := buildCredential(&cfg)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if cred.AuthMechanism != tc.wantMech {
				t.Errorf("AuthMechanism = %q, want %q", cred.AuthMechanism, tc.wantMech)
			}
			if cred.Username != tc.wantUser {
				t.Errorf("Username = %q, want %q", cred.Username, tc.wantUser)
			}
			if cred.Password != tc.wantPass {
				t.Errorf("Password = %q, want %q", cred.Password, tc.wantPass)
			}
			if cred.PasswordSet != tc.wantPassSet {
				t.Errorf("PasswordSet = %v, want %v", cred.PasswordSet, tc.wantPassSet)
			}
			if cred.AuthSource != tc.wantSource {
				t.Errorf("AuthSource = %q, want %q", cred.AuthSource, tc.wantSource)
			}
			if tc.wantProps != nil && !reflect.DeepEqual(cred.AuthMechanismProperties, tc.wantProps) {
				t.Errorf("AuthMechanismProperties = %v, want %v", cred.AuthMechanismProperties, tc.wantProps)
			}
		})
	}
}

// TestProxyDialerErrorsRedactCredentials checks that an invalid proxy URL is
// reported without the credentials it contains.
func TestProxyDialerErrorsRedactCredentials(t *testing.T) {
	for _, proxyURL := range []string{
		"socks5://user:pr0xy-secret@proxy:%zz",
		"http://user:pr0xy-secret@proxy:1080",
	} {
		_, err := proxyDialer(&ClientConfig{Proxy: proxyURL})
		if err == nil {
			t.Fatalf("proxyDialer(%q): expected an error", proxyURL)
		}
		if strings.Contains(err.Error(), "pr0xy-secret") {
			t.Errorf("proxyDialer(%q) error leaks the password: %v", proxyURL, err)
		}
	}
}

// TestConnectionLogFieldsOmitCredentials checks that the connection debug log
// fields carry no password, connection string or auth mechanism property.
func TestConnectionLogFieldsOmitCredentials(t *testing.T) {
	c := &ClientConfig{
		ConnectionString:        "mongodb://uri-user:uri-secret@db.example.com:27017",
		Username:                "root",
		Password:                "pw-secret",
		DB:                      "admin",
		RetryWrites:             true,
		Proxy:                   "socks5://proxy-user:proxy-secret@proxy:1080",
		AuthMechanism:           "MONGODB-AWS",
		AuthMechanismProperties: map[string]string{"AWS_SESSION_TOKEN": "token-secret"},
	}
	opts, err := c.clientOptions()
	if err != nil {
		t.Fatalf("clientOptions: %v", err)
	}
	got := fmt.Sprint(connectionLogFields(c, opts))
	for _, secret := range []string{"uri-secret", "pw-secret", "proxy-secret", "token-secret"} {
		if strings.Contains(got, secret) {
			t.Errorf("log fields leak %q: %s", secret, got)
		}
	}
	if !strings.Contains(got, "db.example.com:27017") {
		t.Errorf("log fields should name the host: %s", got)
	}
}

// TestClientOptionsKeepsConnectionStringOptions checks that the provider's URI
// options are appended to a connection string without corrupting the options
// and database it already has.
func TestClientOptionsKeepsConnectionStringOptions(t *testing.T) {
	cases := []struct {
		name, uri, want string
	}{
		{"hosts only", "mongodb://h:27017", "mongodb://h:27017/?retrywrites=true&replicaSet=rs"},
		{"trailing slash", "mongodb://h:27017/", "mongodb://h:27017/?retrywrites=true&replicaSet=rs"},
		{"database", "mongodb://h:27017/db", "mongodb://h:27017/db?retrywrites=true&replicaSet=rs"},
		{"options", "mongodb://u:p@h1:1,h2:2/db?authSource=admin", "mongodb://u:p@h1:1,h2:2/db?authSource=admin&retrywrites=true&replicaSet=rs"},
		{"empty query", "mongodb://h/?", "mongodb://h/?retrywrites=true&replicaSet=rs"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := appendURIOptions(tc.uri, "retrywrites=true&replicaSet=rs"); got != tc.want {
				t.Errorf("appendURIOptions(%q) = %q, want %q", tc.uri, got, tc.want)
			}
		})
	}

	c := &ClientConfig{ConnectionString: "mongodb://u:p@h:27017/db?authSource=other", RetryWrites: false, ReplicaSet: "rs0"}
	opts, err := c.clientOptions()
	if err != nil {
		t.Fatalf("clientOptions: %v", err)
	}
	if opts.Auth == nil || opts.Auth.AuthSource != "other" {
		t.Errorf("authSource from the connection string was not kept: %+v", opts.Auth)
	}
	if opts.RetryWrites == nil || *opts.RetryWrites {
		t.Errorf("retrywrites=false was not applied: %v", opts.RetryWrites)
	}
	if opts.ReplicaSet == nil || *opts.ReplicaSet != "rs0" {
		t.Errorf("replicaSet was not applied: %v", opts.ReplicaSet)
	}
}

// TestMongoClientInitErrorsRedactCredentials checks that connection string
// errors from the driver don't repeat the password in the connection string.
func TestMongoClientInitErrorsRedactCredentials(t *testing.T) {
	for _, cs := range []string{
		"mongodb://user:uri-secret%zz@h:27017",
		"mongodb://user:uri-secret@h:notaport",
		"mongodb://user:uri-secret@h/?ssl=maybe",
		"mongodb+srv://user:uri-secret@h:27017",
	} {
		conf := &MongoDatabaseConfiguration{Config: &ClientConfig{ConnectionString: cs}, MaxConnLifetime: 1}
		_, err := MongoClientInit(t.Context(), conf)
		if err == nil {
			t.Fatalf("MongoClientInit(%q): expected an error", cs)
		}
		if strings.Contains(err.Error(), "uri-secret") {
			t.Errorf("MongoClientInit(%q) error leaks the password: %v", cs, err)
		}
		t.Logf("%s => %v", cs, err)
	}
}
