/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
)

// Credential sources (ADR-014 amendment 2026-12-14, decision 4). Unset is
// CredentialsSecret.
const (
	// CredentialsSecret: static keys, which the Job maps from the user's
	// Secret onto AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY.
	CredentialsSecret = "secret"
	// CredentialsAWS: the AWS SDK's default chain (IRSA web identity, EKS Pod
	// Identity container credentials, ...). The Job sets no key.
	CredentialsAWS = "aws"
	// CredentialsHuaweiCCEPodIdentity: the platform's pod-identity endpoint,
	// which speaks its own dialect (podIdentityProvider).
	CredentialsHuaweiCCEPodIdentity = "huawei-cce-pod-identity"
)

const (
	envAccessKeyID     = "AWS_ACCESS_KEY_ID"
	envSecretAccessKey = "AWS_SECRET_ACCESS_KEY"
	envSessionToken    = "AWS_SESSION_TOKEN"
	// The pod-identity platform injects these into a pod it binds an
	// identity to.
	envHCCredentialsURI = "HC_CONTAINER_CREDENTIALS_FULL_URI"
	envHCTokenFile      = "HC_CONTAINER_AUTHORIZATION_TOKEN_FILE"
)

// podIdentityAttempts and podIdentityBackoff: the endpoint answers 500 and
// throttles at times, so a request is tried five times, 1 s to 8 s apart.
const podIdentityAttempts = 5

func podIdentityBackoff(attempt int) time.Duration {
	return min(time.Second<<attempt, 8*time.Second)
}

// credentialsProvider resolves a credential source to the provider the S3
// client uses. Pure but for getenv; nil means the SDK's default chain.
func credentialsProvider(source string, getenv func(string) string, client *http.Client) (aws.CredentialsProvider, error) {
	switch source {
	case "", CredentialsSecret:
		id, secret := getenv(envAccessKeyID), getenv(envSecretAccessKey)
		if id == "" || secret == "" {
			return nil, fmt.Errorf("credentials source %s needs %s and %s, from the Secret storage.credentialsSecretName names",
				CredentialsSecret, envAccessKeyID, envSecretAccessKey)
		}
		return credentials.NewStaticCredentialsProvider(id, secret, getenv(envSessionToken)), nil
	case CredentialsAWS:
		return nil, nil
	case CredentialsHuaweiCCEPodIdentity:
		uri, tokenFile := getenv(envHCCredentialsURI), getenv(envHCTokenFile)
		for name, v := range map[string]string{envHCCredentialsURI: uri, envHCTokenFile: tokenFile} {
			if v == "" {
				return nil, fmt.Errorf("credentials source %s: %s is not set; the platform injects it into a pod "+
					"whose ServiceAccount has a pod identity and which carries the platform's injection label",
					CredentialsHuaweiCCEPodIdentity, name)
			}
		}
		return aws.NewCredentialsCache(&podIdentityProvider{uri: uri, tokenFile: tokenFile, client: client,
			attempts: podIdentityAttempts, backoff: podIdentityBackoff},
			func(o *aws.CredentialsCacheOptions) { o.ExpiryWindow = 5 * time.Minute }), nil
	default:
		return nil, fmt.Errorf("unknown credentials source %q", source)
	}
}

// podIdentityProvider reads the pod-identity endpoint: POST "{}" with the
// projected token as the Authorization header (no scheme), answered by
// {"credentials":{"accessKeyId","secretAccessKey","securityToken","expiration"}}.
// The SDK's container provider cannot: it sends GET and expects AWS's field
// names. Connection errors, 5xx and 429 are retried with backoff; another
// status is an answer.
type podIdentityProvider struct {
	uri, tokenFile string
	client         *http.Client
	attempts       int
	backoff        func(attempt int) time.Duration
}

type podIdentityResponse struct {
	Credentials struct {
		AccessKeyID     string `json:"accessKeyId"`
		SecretAccessKey string `json:"secretAccessKey"`
		SecurityToken   string `json:"securityToken"`
		Expiration      string `json:"expiration"`
	} `json:"credentials"`
}

// errRetryable marks a failure worth another attempt.
var errRetryable = errors.New("retryable")

// Retrieve implements aws.CredentialsProvider.
func (p *podIdentityProvider) Retrieve(ctx context.Context) (aws.Credentials, error) {
	var err error
	for attempt := range p.attempts {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return aws.Credentials{}, ctx.Err()
			case <-time.After(p.backoff(attempt - 1)):
			}
		}
		var c aws.Credentials
		if c, err = p.fetch(ctx); err == nil || !errors.Is(err, errRetryable) {
			return c, err
		}
	}
	return aws.Credentials{}, fmt.Errorf("%s: %d attempts: %w", CredentialsHuaweiCCEPodIdentity, p.attempts, err)
}

func (p *podIdentityProvider) fetch(ctx context.Context) (aws.Credentials, error) {
	// Read on every request: the projected token is rotated in place.
	token, err := os.ReadFile(p.tokenFile)
	if err != nil {
		return aws.Credentials{}, fmt.Errorf("%s: read the token: %w", CredentialsHuaweiCCEPodIdentity, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.uri, bytes.NewReader([]byte("{}")))
	if err != nil {
		return aws.Credentials{}, err
	}
	req.Header.Set("Authorization", strings.TrimSpace(string(token)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return aws.Credentials{}, fmt.Errorf("%w: %w", errRetryable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return aws.Credentials{}, fmt.Errorf("%w: read the response: %w", errRetryable, err)
	}
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("%s answered HTTP %d: %s", p.uri, resp.StatusCode, strings.TrimSpace(string(body)))
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
			return aws.Credentials{}, fmt.Errorf("%w: %w", errRetryable, err)
		}
		return aws.Credentials{}, fmt.Errorf("%s: %w", CredentialsHuaweiCCEPodIdentity, err)
	}
	var r podIdentityResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return aws.Credentials{}, fmt.Errorf("%s: the response does not parse: %w", CredentialsHuaweiCCEPodIdentity, err)
	}
	rc := r.Credentials
	if rc.AccessKeyID == "" || rc.SecretAccessKey == "" {
		return aws.Credentials{}, fmt.Errorf("%s: the response carries no accessKeyId or secretAccessKey", CredentialsHuaweiCCEPodIdentity)
	}
	c := aws.Credentials{AccessKeyID: rc.AccessKeyID, SecretAccessKey: rc.SecretAccessKey,
		SessionToken: rc.SecurityToken, Source: CredentialsHuaweiCCEPodIdentity}
	if rc.Expiration != "" {
		if c.Expires, err = parsePodIdentityExpiration(rc.Expiration); err != nil {
			return aws.Credentials{}, fmt.Errorf("%s: %w", CredentialsHuaweiCCEPodIdentity, err)
		}
		c.CanExpire = true
	}
	return c, nil
}

// parsePodIdentityExpiration reads the endpoint's expiration, an RFC 3339
// time such as 2026-12-15T15:04:05.123Z, in UTC.
func parsePodIdentityExpiration(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("expiration %q is not an RFC 3339 time: %w", s, err)
	}
	return t.UTC(), nil
}

// principalLine is what a Job logs about the credentials it obtained: the
// source, the access key id's first four characters and the expiry. Never a
// secret, never the whole key id.
func principalLine(source string, c aws.Credentials) string {
	if source == "" {
		source = CredentialsSecret
	}
	id := c.AccessKeyID
	if len(id) > 4 {
		id = id[:4]
	}
	expires := "never"
	if c.CanExpire {
		expires = c.Expires.UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("credentials: source=%s accessKeyID=%s… expires=%s", source, id, expires)
}
