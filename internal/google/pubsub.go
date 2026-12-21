package google

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"net/http"
	"net/url"

	"github.com/jmckible/pneu/internal/jsonopt"
)

func topicPath(project, topic string) string { return "/v1/projects/" + project + "/topics/" + topic }
func subPath(project, sub string) string     { return "/v1/projects/" + project + "/subscriptions/" + sub }

// checkNames guards every Pub/Sub call: the paths are built from these
// alone.
func checkNames(access, project, resource string) bool {
	return printable(access, MaxAccess) && ValidProject(project) && (resource == "" || resourceRE.MatchString(resource))
}

// ProbeTopics lists one topic in project (topics.list): a permission
// probe that the owner's token reaches the project's Pub/Sub, not an
// identity check.
func (a *API) ProbeTopics(ctx context.Context, access, project string) error {
	if !checkNames(access, project, "") {
		return fail(OpTopicList, CodeUnknown)
	}
	_, err := a.call(ctx, request{op: OpTopicList, host: PubSubHost, method: http.MethodGet,
		path: "/v1/projects/" + project + "/topics", query: url.Values{"pageSize": {"1"}}, bearer: access})
	return err
}

// GetTopic checks that topic exists in project.
func (a *API) GetTopic(ctx context.Context, access, project, topic string) error {
	if !checkNames(access, project, topic) {
		return fail(OpTopicGet, CodeUnknown)
	}
	b, err := a.call(ctx, request{op: OpTopicGet, host: PubSubHost, method: http.MethodGet,
		path: topicPath(project, topic), bearer: access})
	if err != nil {
		return err
	}
	if !namesItself(b, "projects/"+project+"/topics/"+topic) {
		return fail(OpTopicGet, CodeUnknown)
	}
	return nil
}

// EnsureTopic creates topic in project, or finds it there already;
// created says which. Idempotent (C5).
func (a *API) EnsureTopic(ctx context.Context, access, project, topic string) (created bool, err error) {
	if !checkNames(access, project, topic) {
		return false, fail(OpTopicMake, CodeUnknown)
	}
	b, err := a.call(ctx, request{op: OpTopicMake, host: PubSubHost, method: http.MethodPut,
		path: topicPath(project, topic), bearer: access, json: []byte("{}")})
	if CodeOf(err) == CodeConflict {
		return false, a.GetTopic(ctx, access, project, topic)
	}
	if err != nil {
		return false, err
	}
	if !namesItself(b, "projects/"+project+"/topics/"+topic) {
		return false, fail(OpTopicMake, CodeUnknown)
	}
	return true, nil
}

// namesItself reports whether a resource's answer has name want.
func namesItself(b []byte, want string) bool {
	var r struct {
		Name string `json:"name"`
	}
	return jsonv2.Unmarshal(b, &r, jsonopt.NoNull) == nil && r.Name == want
}

// The subscription D4 provisions.
const (
	AckDeadlineSeconds = 30
	MessageRetention   = "3600s"
)

// MismatchError: an existing subscription differs from D4's in Field, one
// of the Field* constants (never Google's words). OtherInstall: it's
// labelled as another server's (K9).
type MismatchError struct {
	Field        string
	OtherInstall bool
}

func (e *MismatchError) Error() string {
	if e.OtherInstall {
		return "google: the subscription belongs to another pneu server (" + InstallLabel + " label)"
	}
	return "google: the subscription differs from pneu's in " + e.Field
}

// The fields a subscription is compared on.
const (
	FieldName       = "name"
	FieldTopic      = "topic"
	FieldPush       = "pushConfig"
	FieldBigQuery   = "bigqueryConfig"
	FieldStorage    = "cloudStorageConfig"
	FieldBigtable   = "bigtableConfig"
	FieldAck        = "ackDeadlineSeconds"
	FieldRetention  = "messageRetentionDuration"
	FieldLabel      = "labels." + InstallLabel
	FieldExpiration = "expirationPolicy"
	FieldFilter     = "filter"
	FieldDeadLetter = "deadLetterPolicy"
	FieldTransforms = "messageTransforms"
	FieldDetached   = "detached"
)

// EnsureSubscription creates the pull subscription sub on topic in
// project, labelled with install (D4): ack deadline 30s, retention 1h,
// never expiring, no filter, dead-letter, transform or detachment. One
// that exists already must match all of that, label included, or it's a
// *MismatchError naming the field. created says which.
func (a *API) EnsureSubscription(ctx context.Context, access, project, sub, topic, install string) (created bool, err error) {
	if !checkNames(access, project, sub) || !resourceRE.MatchString(topic) || !ValidInstall(install) {
		return false, fail(OpSubMake, CodeUnknown)
	}
	body, _ := json.Marshal(struct {
		Topic              string            `json:"topic"`
		Labels             map[string]string `json:"labels"`
		AckDeadlineSeconds int               `json:"ackDeadlineSeconds"`
		Retention          string            `json:"messageRetentionDuration"`
		Expiration         struct{}          `json:"expirationPolicy"` // {}: never (omitted means 31 days)
	}{
		Topic:              "projects/" + project + "/topics/" + topic,
		Labels:             map[string]string{InstallLabel: install},
		AckDeadlineSeconds: AckDeadlineSeconds,
		Retention:          MessageRetention,
	})
	b, err := a.call(ctx, request{op: OpSubMake, host: PubSubHost, method: http.MethodPut,
		path: subPath(project, sub), bearer: access, json: body})
	if CodeOf(err) == CodeConflict {
		return false, a.CheckSubscription(ctx, access, project, sub, topic, install)
	}
	if err != nil {
		return false, err
	}
	// What Google made, held to what was asked: a field it dropped shows.
	if err := compareSubscription(b, project, sub, topic, install); err != nil {
		return true, wrapShape(OpSubMake, err)
	}
	return true, nil
}

// CheckSubscription reads sub and compares it with D4's (see
// EnsureSubscription).
func (a *API) CheckSubscription(ctx context.Context, access, project, sub, topic, install string) error {
	if !checkNames(access, project, sub) || !resourceRE.MatchString(topic) || !ValidInstall(install) {
		return fail(OpSubGet, CodeUnknown)
	}
	b, err := a.call(ctx, request{op: OpSubGet, host: PubSubHost, method: http.MethodGet,
		path: subPath(project, sub), bearer: access})
	if err != nil {
		return err
	}
	return wrapShape(OpSubGet, compareSubscription(b, project, sub, topic, install))
}

// wrapShape passes a *MismatchError through and turns any other error
// (an unreadable answer) into fail(op, CodeUnknown).
func wrapShape(op Op, err error) error {
	var me *MismatchError
	if err == nil || errors.As(err, &me) {
		return err
	}
	return fail(op, CodeUnknown)
}

// compareSubscription holds a subscription resource to D4's shape.
func compareSubscription(b []byte, project, sub, topic, install string) error {
	// An object field here must be absent or have nothing set in it.
	type empty map[string]jsontext.Value
	var r struct {
		Name       string           `json:"name"`
		Topic      string           `json:"topic"`
		Push       empty            `json:"pushConfig"`
		BigQuery   empty            `json:"bigqueryConfig"`
		Storage    empty            `json:"cloudStorageConfig"`
		Bigtable   empty            `json:"bigtableConfig"`
		DeadLetter empty            `json:"deadLetterPolicy"`
		Ack        uint64           `json:"ackDeadlineSeconds"`
		Retention  string           `json:"messageRetentionDuration"`
		Filter     string           `json:"filter"`
		Detached   bool             `json:"detached"`
		Transforms []jsontext.Value `json:"messageTransforms"`
		Labels     empty            `json:"labels"`
		Expiration empty            `json:"expirationPolicy"`
	}
	if jsonv2.Unmarshal(b, &r, jsonopt.NoNull) != nil ||
		len(r.Name) > 512 || len(r.Topic) > 512 || r.Ack > 1<<20 || len(r.Retention) > 64 || len(r.Filter) > 1024 {
		return errShape
	}
	var label string
	raw, hasLabel := r.Labels[InstallLabel]
	if hasLabel && (jsonv2.Unmarshal(raw, &label, jsonopt.NoNull) != nil || len(label) > 63) {
		return errShape
	}
	expiration := ""
	for k, v := range r.Expiration {
		var ttl string
		if k == "ttl" && (jsonv2.Unmarshal(v, &ttl, jsonopt.NoNull) != nil || len(ttl) > 64) {
			return errShape
		}
		if k != "ttl" || ttl != "" {
			expiration = FieldExpiration
		}
	}
	mismatch := ""
	for _, f := range []struct {
		set   bool
		field string
	}{
		{len(r.Push) > 0, FieldPush},
		{len(r.BigQuery) > 0, FieldBigQuery},
		{len(r.Storage) > 0, FieldStorage},
		{len(r.Bigtable) > 0, FieldBigtable},
		{len(r.DeadLetter) > 0, FieldDeadLetter},
		{len(r.Transforms) > 0, FieldTransforms},
		{expiration != "", FieldExpiration},
	} {
		if f.set && mismatch == "" {
			mismatch = f.field
		}
	}
	switch {
	case hasLabel && label != install:
		return &MismatchError{Field: FieldLabel, OtherInstall: true}
	case r.Name != "projects/"+project+"/subscriptions/"+sub:
		return &MismatchError{Field: FieldName}
	case r.Topic != "projects/"+project+"/topics/"+topic:
		return &MismatchError{Field: FieldTopic}
	case !hasLabel:
		return &MismatchError{Field: FieldLabel}
	case mismatch != "":
		return &MismatchError{Field: mismatch}
	case r.Ack != AckDeadlineSeconds:
		return &MismatchError{Field: FieldAck}
	case r.Retention != MessageRetention:
		return &MismatchError{Field: FieldRetention}
	case r.Expiration == nil:
		return &MismatchError{Field: FieldExpiration}
	case r.Filter != "":
		return &MismatchError{Field: FieldFilter}
	case r.Detached:
		return &MismatchError{Field: FieldDetached}
	}
	return nil
}

// Pull bounds (D5).
const (
	MaxMessages = 10
	MaxAckID    = 512
)

// Pull asks sub for up to MaxMessages messages (subscriptions.pull) and
// returns their ack IDs only: a message is a nudge, and its body is never
// decoded. Empty means Google answered with none. Bounded by the API's
// PullTimeout as well as ctx.
func (a *API) Pull(ctx context.Context, access, project, sub string) ([]string, error) {
	if !checkNames(access, project, sub) {
		return nil, fail(OpPull, CodeUnknown)
	}
	b, err := a.call(ctx, request{op: OpPull, host: PubSubHost, method: http.MethodPost,
		path: subPath(project, sub) + ":pull", bearer: access,
		json: []byte(`{"maxMessages":10}`), timeout: a.opts.PullTimeout})
	if err != nil {
		return nil, err
	}
	var r struct {
		Received jsontext.Value `json:"receivedMessages"`
	}
	if jsonv2.Unmarshal(b, &r, jsonopt.NoNull) != nil {
		return nil, fail(OpPull, CodeUnknown)
	}
	type received struct {
		AckID string `json:"ackId"` // message, deliveryAttempt: never decoded
	}
	var got []received
	if r.Received != nil {
		var err error
		if got, err = jsonopt.Array[received](r.Received, MaxMessages, jsonopt.NoNull); err != nil {
			return nil, fail(OpPull, CodeUnknown)
		}
	}
	var ids []string
	for _, m := range got {
		if !printable(m.AckID, MaxAckID) {
			return nil, fail(OpPull, CodeUnknown)
		}
		ids = append(ids, m.AckID)
	}
	return ids, nil
}

// Ack acknowledges ackIDs on sub (subscriptions.acknowledge): 1 to
// MaxMessages IDs, each one Pull returned.
func (a *API) Ack(ctx context.Context, access, project, sub string, ackIDs []string) error {
	if !checkNames(access, project, sub) || len(ackIDs) == 0 || len(ackIDs) > MaxMessages {
		return fail(OpAck, CodeUnknown)
	}
	for _, id := range ackIDs {
		if !printable(id, MaxAckID) {
			return fail(OpAck, CodeUnknown)
		}
	}
	body, _ := json.Marshal(struct {
		AckIDs []string `json:"ackIds"`
	}{ackIDs})
	_, err := a.call(ctx, request{op: OpAck, host: PubSubHost, method: http.MethodPost,
		path: subPath(project, sub) + ":acknowledge", bearer: access, json: body})
	return err
}
