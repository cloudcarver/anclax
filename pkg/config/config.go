package config

import (
	"fmt"
	"time"
)

const DefaultLeaseRenewalMaxConnections int32 = 10

type Pg struct {
	// (Required) The DSN (Data Source Name) for postgres database connection. If specified, Host, Port, User, Password, Db, and SSLMode settings will be ignored.
	DSN *string `yaml:"dsn"`

	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	User     string `yaml:"user"`
	Password string `yaml:"password"`
	Db       string `yaml:"db"`

	// (Optional) The SSL mode for postgres connection, default is "required". Other options are "disable", "verify-ca", "verify-full".
	SSLMode string `yaml:"sslmode"`
}

type Auth struct {
	AccessExpiry *time.Duration `yaml:"accessexp"`

	RefreshExpiry *time.Duration `yaml:"refreshexp"`

	// (Optional) Whether to enable single session, default is false.
	// If enabled, the user can only have one session at a time, login from different devices will invalidate the previous session.
	SingleSession bool `yaml:"singlesession"`
}

type TestAccount struct {
	// The password of the test account, if not set, there will be no test account
	Password string `yaml:"password"`
}

type TaskListener struct {
	// Interval between shared WaitForTask status checks. Defaults to 1s and must be positive.
	PollInterval *time.Duration `yaml:"pollInterval"`
}

type Worker struct {
	// (Optional) Whether to disable the worker, default is false
	Disable bool `yaml:"disable"`

	EnableHTTPTrigger bool `yaml:"enableHttpTrigger"`

	// (Optional) Max business tasks admitted through finalization, default is 10.
	// Built-in worker control tasks have one additional independent slot.
	Concurrency *int `yaml:"concurrency"`

	// (Optional) Tasks per automatic claim, 1..256, default 32. One batch is in flight per worker.
	ClaimBatchSize *int `yaml:"claimBatchSize"`

	// Interval between worker polls for tasks to claim. Defaults to 1s.
	PollInterval *time.Duration `yaml:"pollinterval"`

	// (Optional) Heartbeat interval for worker registry, default is 3s
	HeartbeatInterval *time.Duration `yaml:"heartbeatInterval"`

	// (Optional) Task lock TTL, default is 9s
	LockTTL *time.Duration `yaml:"lockTtl"`

	// (Optional) Task lock refresh interval, default is heartbeat interval
	LockRefreshInterval *time.Duration `yaml:"lockRefreshInterval"`

	// (Optional) Maximum connections in the dedicated task lease renewal pool, default is 10.
	LeaseRenewalMaxConnections *int32 `yaml:"leaseRenewalMaxConnections"`

	// (Optional) Worker labels for task filtering
	Labels []string `yaml:"labels"`

	// (Optional) Static worker ID (UUID). If unset, a random UUID is generated.
	WorkerID *string `yaml:"workerId"`

	// (Optional) Maximum percentage (0-100) of worker concurrency allowed for strict-priority tasks. Default is 100.
	MaxStrictPercentage *int `yaml:"maxStrictPercentage"`

	// (Optional) Fallback poll interval for runtime scheduling config refresh when notifications are missed/unavailable. Disabled by default.
	RuntimeConfigPollInterval *time.Duration `yaml:"runtimeConfigPollInterval"`

	// (Optional) Whether to use the legacy worker implementation. Default is false (worker v2).
	UseLegacyWorker bool `yaml:"useLegacyWorker"`
}

func (w Worker) LeaseRenewalConnectionLimit() (int32, error) {
	if w.LeaseRenewalMaxConnections == nil {
		return DefaultLeaseRenewalMaxConnections, nil
	}
	if *w.LeaseRenewalMaxConnections < 1 {
		return 0, fmt.Errorf("worker.leaseRenewalMaxConnections must be positive")
	}
	return *w.LeaseRenewalMaxConnections, nil
}

type Debug struct {
	// (Optional) Whether to enable the debug server, default is false
	Enable bool `yaml:"enable"`

	// (Optional) The host of the debug server, default is 127.0.0.1.
	// Set an external address only when the listener is protected by a trusted
	// management network.
	Host string `yaml:"host"`

	// (Optional) The port of the debug server, default is 8777
	Port int `yaml:"port"`
}

type Metrics struct {
	// (Optional) Whether to enable the metrics server, default is false.
	Enable bool `yaml:"enable"`

	// (Optional) The host of the metrics server, default is 127.0.0.1.
	// Set an external address only when the listener is protected by a trusted
	// management network.
	Host string `yaml:"host"`

	// (Optional) The port of the metrics server, default is 9020.
	Port int `yaml:"port"`
}

type Config struct {
	// (Optional) The path of file to store the initialization data, if not set, skip the initialization
	Init string `yaml:"init"`

	// (Optional) The host of the anclax server, default is localhost.
	Host string `yaml:"host"`

	// (Optional) The port of the anclax server, default is 8020
	Port int `yaml:"port"`

	// The Auth configuration
	Auth Auth `yaml:"auth"`

	// The postgres configuration
	Pg Pg `yaml:"pg"`

	// The test account configuration
	TestAccount *TestAccount `yaml:"testaccount"`

	// (Optional) Whether to enable the default simple auth endpoints (/auth/sign-in and /auth/sign-up), default is false.
	EnableSimpleAuth bool `yaml:"enableSimpleAuth"`

	// (Optional, deprecated) Whether to disable the default sign-up endpoint, default is false.
	DisableDefaultSignUp bool `yaml:"disableDefaultSignUp"`

	// Deprecated: use Metrics. Setting this field keeps the legacy metrics
	// listener enabled on the configured port, binding to loopback unless
	// Metrics.Host explicitly selects another address. Metrics.Port takes precedence.
	MetricsPort int `yaml:"metricsport"`

	Metrics Metrics `yaml:"metrics"`

	Worker Worker `yaml:"worker"`

	TaskListener TaskListener `yaml:"taskListener"`

	Debug Debug `yaml:"debug"`

	// (Optional) The timeout for the request, default is no timeout
	RequestTimeout *time.Duration `yaml:"requesttimeout"`
}
