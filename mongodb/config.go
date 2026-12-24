package mongodb

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/terraform-plugin-log/tflog"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/net/proxy"
)

type ClientConfig struct {
	ConnectionString        string
	Host                    string
	Port                    string
	Username                string
	Password                string
	DB                      string
	Tls                     bool
	InsecureSkipVerify      bool
	ReplicaSet              string
	RetryWrites             bool
	Certificate             string
	ClientCertificate       string
	ClientKey               string
	ServerAPIVersion        string
	AppName                 string
	Direct                  bool
	Proxy                   string
	AuthMechanism           string
	AuthMechanismProperties map[string]string
}
type DbUser struct {
	Name          string `json:"name"`
	Password      string `json:"password"`
	AuthMechanism string `json:"authMechanism,omitempty"`
}

type Role struct {
	Role string `json:"role"`
	Db   string `json:"db"`
}

func (role Role) String() string {
	return fmt.Sprintf("{ role : %s , db : %s }", role.Role, role.Db)
}

type PrivilegeDto struct {
	Db         string   `json:"db"`
	Collection string   `json:"collection"`
	Cluster    bool     `json:"cluster"`
	Actions    []string `json:"actions"`
}

type Privilege struct {
	// Resource is a Resource, or clusterResource for cluster-wide actions.
	Resource any      `json:"resource"`
	Actions  []string `json:"actions"`
}
type SingleResultGetUser struct {
	Users []struct {
		Id         string   `json:"_id"`
		User       string   `json:"user"`
		Db         string   `json:"db"`
		Mechanisms []string `json:"mechanisms"`
		Roles      []Role   `json:"roles"`
	} `json:"users"`
}
type SingleResultGetRole struct {
	Roles []struct {
		Role           string `json:"role"`
		Db             string `json:"db"`
		InheritedRoles []Role `json:"inheritedRoles"`
		Privileges     []struct {
			Resource struct {
				Db         string `json:"db"`
				Collection string `json:"collection"`
				Cluster    bool   `json:"cluster"`
			} `json:"resource"`
			Actions []string `json:"actions"`
		} `json:"privileges"`
	} `json:"roles"`
}

// appendURIOptions appends URI options (already "&"-joined) to a MongoDB
// connection string, keeping any options and database it already has.
func appendURIOptions(uri, query string) string {
	if i := strings.IndexByte(uri, '?'); i >= 0 {
		if i == len(uri)-1 {
			return uri + query
		}
		return uri + "&" + query
	}
	_, hosts, _ := strings.Cut(uri, "://")
	if strings.Contains(hosts, "/") {
		return uri + "?" + query
	}
	return uri + "/?" + query
}

// clientOptions builds the driver options for the configured connection.
func (c *ClientConfig) clientOptions() (*options.ClientOptions, error) {

	var verify = false
	arguments := []string{"retrywrites=" + strconv.FormatBool(c.RetryWrites)}

	if c.Tls {
		arguments = append(arguments, "tls=true")
	}

	if c.InsecureSkipVerify {
		verify = true
		arguments = append(arguments, "tlsAllowInvalidCertificates=true")
	}

	if c.ReplicaSet != "" && !c.Direct {
		arguments = append(arguments, "replicaSet="+url.QueryEscape(c.ReplicaSet))
	}

	if c.Direct {
		arguments = append(arguments, "connect=direct")
	}

	// Use connection string if given otherwise fallback to Host & Port
	uri := c.ConnectionString
	if len(uri) == 0 {
		uri = "mongodb://" + c.Host + ":" + c.Port
	}
	uri = appendURIOptions(uri, strings.Join(arguments, "&"))

	dialer, dialerErr := proxyDialer(c)

	if dialerErr != nil {
		return nil, dialerErr
	}

	opts := options.Client().ApplyURI(uri).SetDialer(dialer)
	if cred, ok := buildCredential(c); ok {
		opts.SetAuth(cred)
	}

	if c.AppName != "" {
		opts.SetAppName(c.AppName)
	}
	if c.ServerAPIVersion != "" {
		opts.SetServerAPIOptions(options.ServerAPI(options.ServerAPIVersion(c.ServerAPIVersion)))
	}

	if c.Certificate != "" || verify || c.ClientCertificate != "" || c.ClientKey != "" {
		tlsConfig, err := getTLSConfig(opts.TLSConfig, c)
		if err != nil {
			return nil, err
		}
		opts.SetTLSConfig(tlsConfig)
	}
	return opts, nil
}

// connectionLogFields describes the connection for debug logs without
// credentials: no connection string, password or auth mechanism properties.
func connectionLogFields(c *ClientConfig, opts *options.ClientOptions) map[string]any {
	fields := map[string]any{
		"hosts":                opts.Hosts,
		"tls":                  opts.TLSConfig != nil,
		"insecure_skip_verify": c.InsecureSkipVerify,
		"direct":               c.Direct,
		"replica_set":          c.ReplicaSet,
		"auth_database":        c.DB,
		"auth_mechanism":       c.AuthMechanism,
		"username_set":         c.Username != "",
	}
	if c.Proxy != "" {
		if u, err := url.Parse(c.Proxy); err == nil {
			fields["proxy"] = u.Redacted()
		}
	}
	return fields
}

// buildCredential assembles the driver auth credential from the client config.
// It returns ok=false when there is nothing to authenticate with (no mechanism
// and no username/password pair), leaving the connection unauthenticated.
//
// A credential is produced when an explicit auth_mechanism is set OR a
// username/password pair is present. This lets mechanisms that don't use a
// password — MONGODB-X509, MONGODB-AWS (IAM roles), MONGODB-OIDC — authenticate
// with no password. External mechanisms authenticate against the database named
// by auth_database, which must be "$external" for X.509/AWS/OIDC.
func buildCredential(c *ClientConfig) (options.Credential, bool) {
	hasUserPass := len(c.Username) > 0 && len(c.Password) > 0
	if c.AuthMechanism == "" && !hasUserPass {
		return options.Credential{}, false
	}

	cred := options.Credential{
		AuthSource:    c.DB,
		AuthMechanism: c.AuthMechanism,
		Username:      c.Username,
	}
	if len(c.AuthMechanismProperties) > 0 {
		cred.AuthMechanismProperties = c.AuthMechanismProperties
	}
	if c.Password != "" {
		cred.Password = c.Password
		cred.PasswordSet = true
	}
	return cred, true
}

// getTLSConfig adds the provider's TLS settings to the TLS configuration built
// from the connection string (nil when it enables no TLS), so that options set
// there, such as tlsCertificateKeyFile, are kept.
func getTLSConfig(base *tls.Config, c *ClientConfig) (*tls.Config, error) {
	tlsConfig := new(tls.Config)
	if base != nil {
		tlsConfig = base.Clone()
	}
	if c.InsecureSkipVerify {
		tlsConfig.InsecureSkipVerify = true
	}

	// Add every certificate in the PEM bundle; the driver's tlsCAFile option
	// historically used only the first one.
	if c.Certificate != "" {
		tlsConfig.RootCAs = x509.NewCertPool()
		if !tlsConfig.RootCAs.AppendCertsFromPEM([]byte(c.Certificate)) {
			return nil, errors.New("certificate: no PEM-encoded CA certificate found")
		}
	}

	if c.ClientCertificate != "" || c.ClientKey != "" {
		if c.ClientCertificate == "" || c.ClientKey == "" {
			return nil, errors.New("client_certificate and client_key must be set together")
		}
		pair, err := tls.X509KeyPair([]byte(c.ClientCertificate), []byte(c.ClientKey))
		if err != nil {
			return nil, fmt.Errorf("loading client_certificate and client_key: %w", err)
		}
		tlsConfig.Certificates = []tls.Certificate{pair}
	}
	return tlsConfig, nil
}

func (privilege Privilege) String() string {
	return fmt.Sprintf("{ resource : %s , actions : %s }", privilege.Resource, privilege.Actions)
}

// clusterResource is the privilege resource for cluster-wide actions.
var clusterResource = bson.D{{Key: "cluster", Value: true}}

type Resource struct {
	Db         string `json:"db"`
	Collection string `json:"collection"`
}

func (resource Resource) String() string {
	return fmt.Sprintf(" { db : %s , collection : %s }", resource.Db, resource.Collection)
}

func createIAMUser(client *mongo.Client, userName string, roles []Role, authRestrictions bson.A) error {
	rolesValue := roles
	if rolesValue == nil {
		rolesValue = []Role{}
	}
	cmd := bson.D{
		{Key: "createUser", Value: userName},
		{Key: "mechanisms", Value: bson.A{"MONGODB-AWS"}},
		{Key: "roles", Value: rolesValue},
	}
	if len(authRestrictions) > 0 {
		cmd = append(cmd, bson.E{Key: "authenticationRestrictions", Value: authRestrictions})
	}
	result := client.Database("$external").RunCommand(context.Background(), cmd)
	return result.Err()
}

func createUser(client *mongo.Client, user DbUser, roles []Role, database string, authRestrictions bson.A) error {
	var rolesValue interface{} = roles
	if len(roles) == 0 {
		rolesValue = []bson.M{}
	}
	cmd := bson.D{
		{Key: "createUser", Value: user.Name},
		{Key: "pwd", Value: user.Password},
		{Key: "roles", Value: rolesValue},
	}
	if len(authRestrictions) > 0 {
		cmd = append(cmd, bson.E{Key: "authenticationRestrictions", Value: authRestrictions})
	}
	if result := client.Database(database).RunCommand(context.Background(), cmd); result.Err() != nil {
		return result.Err()
	}
	return nil
}

func getUser(client *mongo.Client, username string, database string) (SingleResultGetUser, error) {
	result := client.Database(database).RunCommand(context.Background(), bson.D{{Key: "usersInfo", Value: bson.D{
		{Key: "user", Value: username},
		{Key: "db", Value: database},
	},
	}})
	var decodedResult SingleResultGetUser
	err := result.Decode(&decodedResult)
	if err != nil {
		return decodedResult, err
	}
	return decodedResult, nil
}

func getRole(client *mongo.Client, roleName string, database string) (SingleResultGetRole, error) {
	result := client.Database(database).RunCommand(context.Background(), bson.D{{Key: "rolesInfo", Value: bson.D{
		{Key: "role", Value: roleName},
		{Key: "db", Value: database},
	}}, {Key: "showPrivileges", Value: true}})
	var decodedResult SingleResultGetRole
	err := result.Decode(&decodedResult)
	if err != nil {
		return decodedResult, err
	}
	return decodedResult, nil
}

func createRole(client *mongo.Client, role string, roles []Role, privilege []PrivilegeDto, database string, authRestrictions bson.A) error {
	var privileges []Privilege
	for _, element := range privilege {
		var prv Privilege
		if element.Cluster {
			prv.Resource = clusterResource
		} else {
			prv.Resource = Resource{
				Db:         element.Db,
				Collection: element.Collection,
			}
		}
		prv.Actions = element.Actions
		privileges = append(privileges, prv)
	}

	var privilegesValue interface{} = privileges
	if len(privileges) == 0 {
		privilegesValue = []bson.M{}
	}
	var rolesValue interface{} = roles
	if len(roles) == 0 {
		rolesValue = []bson.M{}
	}
	cmd := bson.D{
		{Key: "createRole", Value: role},
		{Key: "privileges", Value: privilegesValue},
		{Key: "roles", Value: rolesValue},
	}
	if len(authRestrictions) > 0 {
		cmd = append(cmd, bson.E{Key: "authenticationRestrictions", Value: authRestrictions})
	}

	if result := client.Database(database).RunCommand(context.Background(), cmd); result.Err() != nil {
		return result.Err()
	}
	return nil
}

// MongoClientInit returns the provider's MongoDB client, connecting on first use.
// The client is shared by all resources of the provider instance: each
// mongo.Client keeps its own connection pool and monitoring goroutines, so a
// client per operation would leave one pool open per resource. A failed
// connection is not cached; the next call tries again.
func MongoClientInit(ctx context.Context, conf *MongoDatabaseConfiguration) (*mongo.Client, error) {
	conf.mu.Lock()
	defer conf.mu.Unlock()
	if conf.client != nil {
		return conf.client, nil
	}

	c := conf.Config
	opts, err := c.clientOptions()
	if err != nil {
		return nil, err
	}
	fields := connectionLogFields(c, opts)
	tflog.Debug(ctx, "Connecting to MongoDB", fields)

	// In MongoDB driver v2, mongo.Connect() no longer accepts a context parameter
	client, err := mongo.Connect(opts)
	if err != nil {
		return nil, fmt.Errorf("connecting to %s: %w", mongoTarget(opts), err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, conf.MaxConnLifetime*time.Second)
	defer cancel()
	// client.Connect is deprecated, already connected by mongo.Connect above
	if err := client.Ping(pingCtx, nil); err != nil {
		_ = client.Disconnect(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("connecting to %s: %w", mongoTarget(opts), err)
	}
	tflog.Debug(ctx, "Connected to MongoDB", fields)
	conf.client = client
	return client, nil
}

func proxyDialer(c *ClientConfig) (options.ContextDialer, error) {
	if c.Proxy == "" {
		return asContextDialer(proxy.FromEnvironment())
	}

	proxyURL, err := url.Parse(c.Proxy)
	if err != nil {
		// *url.Error repeats the whole URL, including any user:password.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, fmt.Errorf("invalid proxy URL: %w", err)
	}
	dialer, err := proxy.FromURL(proxyURL, proxy.Direct)
	if err != nil {
		return nil, fmt.Errorf("invalid proxy URL %s: %w", proxyURL.Redacted(), err)
	}
	return asContextDialer(dialer)
}

func asContextDialer(d proxy.Dialer) (options.ContextDialer, error) {
	cd, ok := d.(options.ContextDialer)
	if !ok {
		return nil, fmt.Errorf("proxy dialer %T does not support DialContext", d)
	}
	return cd, nil
}

// MongoDatabaseConfiguration is the configured provider data handed to resources.
type MongoDatabaseConfiguration struct {
	Config          *ClientConfig
	MaxConnLifetime time.Duration

	mu     sync.Mutex
	client *mongo.Client
}

// mongoTarget names the hosts being connected to, for error messages.
func mongoTarget(opts *options.ClientOptions) string {
	if len(opts.Hosts) == 0 {
		return "MongoDB"
	}
	return "MongoDB at " + strings.Join(opts.Hosts, ",")
}
