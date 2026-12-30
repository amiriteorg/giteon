// Package ghic implements the checks of the Giteon-Hostile Integration Contract that a JSON Schema
// cannot express: event signatures, service-token claims and build receipts. The contract itself is in
// protocol/ghic/v1alpha1.
package ghic

import (
	"bytes"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// EventTolerance is how far a delivery's timestamp may be from the receiver's clock.
	EventTolerance = 300 * time.Second
	// TokenMaxLifetime and TokenMaxSkew bound a service token.
	TokenMaxLifetime = 600 * time.Second
	TokenMaxSkew     = 60 * time.Second

	minEventSecret     = 32
	receiptPayloadType = "application/vnd.in-toto+json"
	receiptPredicate   = "urn:ghic:v1alpha1:build-receipt"
	statementType      = "https://in-toto.io/Statement/v1"
)

// VerifyEvent checks a Standard Webhooks signature over the raw body. Pass the previous secret as well
// while a key change is under way.
func VerifyEvent(secrets [][]byte, id, timestamp, signature string, body []byte, now time.Time) error {
	sec, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return errors.New("event timestamp is not a number")
	}
	if d := now.Sub(time.Unix(sec, 0)); d > EventTolerance || d < -EventTolerance {
		return errors.New("event timestamp is outside the tolerance")
	}
	var sent [][]byte
	for part := range strings.FieldsSeq(signature) {
		if v, ok := strings.CutPrefix(part, "v1,"); ok {
			if mac, err := base64.StdEncoding.DecodeString(v); err == nil {
				sent = append(sent, mac)
			}
		}
	}
	for _, secret := range secrets {
		if len(secret) < minEventSecret {
			return errors.New("event secret is too short")
		}
		m := hmac.New(sha256.New, secret)
		fmt.Fprintf(m, "%s.%s.", id, timestamp)
		m.Write(body)
		want := m.Sum(nil)
		for _, mac := range sent {
			if hmac.Equal(mac, want) {
				return nil
			}
		}
	}
	return errors.New("event signature does not match")
}

// Claims are a service token's claims, after its signature was verified.
type Claims struct {
	Issuer       string `json:"iss"`
	Subject      string `json:"sub"`
	Audience     string `json:"aud"`
	ConnectionID string `json:"connection_id"`
	IssuedAt     int64  `json:"iat"`
	ExpiresAt    int64  `json:"exp"`
	ID           string `json:"jti"`
	Scope        string `json:"scope"`
}

// Peer is what the receiver has on record for a connection.
type Peer struct {
	Issuer, Subject, Audience, ConnectionID string
}

// Check compares the claims with the record for the connection and with the clock.
func (c Claims) Check(peer Peer, scope string, now time.Time) error {
	issued, expires := time.Unix(c.IssuedAt, 0), time.Unix(c.ExpiresAt, 0)
	switch {
	case c.Issuer != peer.Issuer:
		return errors.New("token has another issuer")
	case c.Subject != peer.Subject:
		return errors.New("token has another subject")
	case c.Audience != peer.Audience:
		return errors.New("token is meant for another service")
	case c.ConnectionID != peer.ConnectionID:
		return errors.New("token is for another connection")
	case !expires.After(issued) || expires.Sub(issued) > TokenMaxLifetime:
		return errors.New("token lifetime is not acceptable")
	case issued.After(now.Add(TokenMaxSkew)):
		return errors.New("token was issued in the future")
	case !now.Before(expires.Add(TokenMaxSkew)):
		return errors.New("token has expired")
	case !slices.Contains(strings.Fields(c.Scope), scope):
		return errors.New("token lacks the scope")
	}
	return nil
}

// Envelope is a DSSE envelope.
type Envelope struct {
	PayloadType string `json:"payloadType"`
	Payload     string `json:"payload"`
	Signatures  []struct {
		KeyID string `json:"keyid"`
		Sig   string `json:"sig"`
	} `json:"signatures"`
}

// Expected is the build Giteon asked for, with the attempt and image the build resource names. A receipt
// has to be about exactly this.
type Expected struct {
	IssuerInstanceID string `json:"issuer_instance_id"`
	ConnectionID     string `json:"connection_id"`
	RequestID        string `json:"request_id"`
	BuildID          string `json:"build_id"`
	AttemptID        string `json:"attempt_id"`
	ProjectID        string `json:"project_id"`
	Environment      string `json:"environment"`
	InstanceID       string `json:"instance_id"`
	RepoID           string `json:"repo_id"`
	ObjectFormat     string `json:"object_format"`
	OID              string `json:"oid"`
	RecipeDigest     string `json:"recipe_digest"`
	PolicyRevision   string `json:"policy_revision"`
	// ArtifactDigest is the image the build resource names, or empty if it names none.
	ArtifactDigest string `json:"artifact_digest"`
}

type statement struct {
	Type    string `json:"_type"`
	Subject []struct {
		Digest struct {
			SHA256 string `json:"sha256"`
		} `json:"digest"`
	} `json:"subject"`
	PredicateType string `json:"predicateType"`
	Predicate     struct {
		IssuerInstanceID string `json:"issuer_instance_id"`
		ConnectionID     string `json:"connection_id"`
		RequestID        string `json:"request_id"`
		BuildID          string `json:"build_id"`
		AttemptID        string `json:"attempt_id"`
		ProjectID        string `json:"project_id"`
		Environment      string `json:"environment"`
		Source           struct {
			InstanceID   string `json:"instance_id"`
			RepoID       string `json:"repo_id"`
			ObjectFormat string `json:"object_format"`
			OID          string `json:"oid"`
		} `json:"source"`
		RecipeDigest   string  `json:"recipe_digest"`
		PolicyRevision string  `json:"policy_revision"`
		ArtifactDigest *string `json:"artifact_digest"`
		Outcome        string  `json:"outcome"`
		Tests          struct {
			Failed int64 `json:"failed"`
		} `json:"tests"`
	} `json:"predicate"`
}

// VerifyReceipt reports whether a receipt proves that the expected build passed. Keys are the ones
// pinned for the connection, by key id. It returns the digest that events use to refer to the receipt.
//
// It does not replace the schema: check the envelope and the payload against that first.
func VerifyReceipt(env Envelope, keys map[string]ed25519.PublicKey, want Expected) (ref string, err error) {
	if env.PayloadType != receiptPayloadType {
		return "", errors.New("receipt has another payload type")
	}
	payload, err := base64.StdEncoding.DecodeString(env.Payload)
	if err != nil {
		return "", errors.New("receipt payload is not base64")
	}
	// DSSE signs the type together with the payload.
	signed := append(fmt.Appendf(nil, "DSSEv1 %d %s %d ", len(env.PayloadType), env.PayloadType, len(payload)), payload...)
	if !slices.ContainsFunc(env.Signatures, func(s struct {
		KeyID string `json:"keyid"`
		Sig   string `json:"sig"`
	}) bool {
		key, known := keys[s.KeyID]
		sig, err := base64.StdEncoding.DecodeString(s.Sig)
		return known && err == nil && ed25519.Verify(key, signed, sig)
	}) {
		return "", errors.New("receipt has no valid signature by a pinned key")
	}

	var st statement
	if err := json.NewDecoder(bytes.NewReader(payload)).Decode(&st); err != nil {
		return "", errors.New("receipt payload is not a statement")
	}
	p := st.Predicate
	if st.Type != statementType || st.PredicateType != receiptPredicate {
		return "", errors.New("receipt is another kind of statement")
	}
	artifact := ""
	if p.ArtifactDigest != nil {
		artifact = *p.ArtifactDigest
	}
	got := Expected{
		IssuerInstanceID: p.IssuerInstanceID, ConnectionID: p.ConnectionID, RequestID: p.RequestID,
		BuildID: p.BuildID, AttemptID: p.AttemptID, ProjectID: p.ProjectID, Environment: p.Environment,
		InstanceID: p.Source.InstanceID, RepoID: p.Source.RepoID, ObjectFormat: p.Source.ObjectFormat, OID: p.Source.OID,
		RecipeDigest: p.RecipeDigest, PolicyRevision: p.PolicyRevision, ArtifactDigest: artifact,
	}
	if got != want {
		return "", errors.New("receipt is about another build")
	}
	if artifact != "" && (len(st.Subject) != 1 || "sha256:"+st.Subject[0].Digest.SHA256 != artifact) {
		return "", errors.New("receipt's subject is not the built image")
	}
	if p.Outcome != "passed" || p.Tests.Failed != 0 {
		return "", errors.New("the build did not pass")
	}
	sum := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}
