package authsink

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/httpx"
)

// actionPrefix starts the action of an explicit auth event, such as auth.sign_in.
const actionPrefix = "auth."

// New returns the auth.EventSink of the audit trail (ADR 0025 decision 4.6).
//
// For a row change of users or memberships (register, user_create,
// role_change, password_reset, password_rehash, member_added, member_removed,
// member_role_changed, operator_set, operator_cleared, invitation_accepted),
// the sink binds the actor to the transaction q with audit.Bind. The trigger
// of the table then writes the event. For sign_in, sign_out, lockout,
// tenant_switched, and invitation_sent, it writes one event auth.<name> on the
// table users with audit.Record. An admin. event keeps its action name.
// An entry event uses the tenants table. When q is nil, it uses pool.
func New(pool *pgxpool.Pool) auth.EventSink {
	return func(ctx context.Context, q auth.Execer, e auth.Event) error {
		var x audit.Execer = q
		if q == nil {
			if pool == nil {
				return errors.New("authsink: no database pool or transaction\nTry: pass the pool from db.Open to authsink.New")
			}
			x = pool
		}
		switch e.Name {
		case auth.EventRegister, auth.EventUserCreate, auth.EventRoleChange, auth.EventPasswordReset, auth.EventPasswordRehash,
			auth.EventMemberAdd, auth.EventMemberRemove, auth.EventMemberRoleChange, auth.EventOperatorSet, auth.EventOperatorClear,
			auth.EventInvitationAccept:
			return audit.Bind(audit.WithActor(ctx, rowActor(ctx, e)), x)
		case auth.EventSignIn, auth.EventSignOut, auth.EventLockout, auth.EventTenantSwitch, auth.EventInvitationSend:
			return audit.Record(ctx, x, recordEvent(ctx, e))
		default:
			return audit.Record(ctx, x, recordEvent(ctx, e))
		}
	}
}

// ActorContext returns ctx with the signed-in user u as the audit actor: the kind
// user, the source api, and the request ID of ctx. Pass it to
// auth.WithActorContext, so handlers reach audit.InTx with this actor.
func ActorContext(ctx context.Context, u auth.User) context.Context {
	actor := userActor(ctx, u, "")
	if e, ok := auth.EntryFrom(ctx); ok {
		actor.ID = e.OperatorID
		actor.Role = "operator"
		actor.Reason = "entry:" + strconv.FormatInt(e.ID, 10)
	}
	return audit.WithActor(ctx, actor)
}

func userActor(ctx context.Context, u auth.User, reason string) audit.Actor {
	return audit.Actor{Kind: audit.KindUser, ID: u.ID, Email: u.Email, Role: u.Role, Source: audit.SourceAPI,
		Reason: reason, RequestID: httpx.RequestIDFrom(ctx)}
}

// rowActor returns the actor of a row change of users.
func rowActor(ctx context.Context, e auth.Event) audit.Actor {
	reason := e.Reason
	switch e.Name {
	case auth.EventRegister:
		// The new account does not have an ID before the insert. An OIDC sign-in
		// that links an existing account has one.
		if reason == "" {
			reason = e.Name
			if e.Method != "" {
				reason += ":" + e.Method
			}
		}
		if e.User.ID != 0 {
			return userActor(ctx, e.User, reason)
		}
		return audit.Actor{Kind: audit.KindSystem, Email: e.User.Email, Role: e.User.Role, Source: audit.SourceAPI,
			Reason: reason, RequestID: httpx.RequestIDFrom(ctx)}
	case auth.EventPasswordReset, auth.EventPasswordRehash:
		// The subject account changes its own password.
		if reason == "" {
			reason = e.Name
		}
		return userActor(ctx, e.User, reason)
	}
	// user_create, role_change, and the membership, operator, and invitation changes.
	if e.Actor != "" {
		return audit.Actor{Kind: audit.KindOperator, Email: e.Actor, Source: audit.SourceCLI, Reason: reason}
	}
	if actor, ok := audit.ActorFrom(ctx); ok {
		if reason != "" {
			actor.Reason = reason
		}
		return actor
	}
	if reason == "" {
		reason = e.Name
	}
	return audit.Actor{Kind: audit.KindSystem, Reason: reason, RequestID: httpx.RequestIDFrom(ctx)}
}

// recordEvent returns the explicit event of a sign-in, a sign-out, a lockout, a
// tenant switch, or an invitation. The event has the tenant of e.User: the
// active tenant of the session (ADR 0043 section 6.4).
func recordEvent(ctx context.Context, e auth.Event) audit.Event {
	ev := audit.Event{Action: actionPrefix + e.Name, Table: "users", RecordID: strconv.FormatInt(e.User.ID, 10), TenantID: e.User.TenantID}
	if e.TenantID != 0 {
		ev.TenantID = e.TenantID
	}
	if strings.HasPrefix(e.Name, "admin.") {
		return adminEvent(ctx, e, ev)
	}
	if e.Method != "" {
		ev.Changes, _ = json.Marshal(map[string]string{"method": e.Method})
	}
	if e.Name == auth.EventLockout {
		// The account owner did not act: the failed logins come from anybody.
		// The subject is the record ID. The actor is the app.
		ev.Actor = audit.Actor{Kind: audit.KindSystem, Source: audit.SourceAPI, Reason: e.Name, RequestID: httpx.RequestIDFrom(ctx)}
		return ev
	}
	ev.Actor = userActor(ctx, e.User, e.Reason)
	return ev
}

// adminEvent keeps the action name and maps the fields of an operator entry.
func adminEvent(ctx context.Context, e auth.Event, ev audit.Event) audit.Event {
	ev.Action = e.Name
	ev.Table = "tenants"
	ev.RecordID = strconv.FormatInt(ev.TenantID, 10)
	ev.Actor = userActor(ctx, e.User, e.Reason)
	ev.Actor.Role = "operator"
	changes := map[string]any{}
	if e.EntryID != 0 {
		changes["entry_id"] = map[string]any{"new": e.EntryID}
	}
	switch e.Name {
	case "admin.tenant.entered":
		changes["expires_at"] = map[string]any{"new": e.Until}
	case "admin.tenant.write_started":
		changes["write_until"] = map[string]any{"new": e.Until}
	case "admin.tenant.viewed", "admin.tenant.write":
		path := e.Path
		if len(path) > 256 {
			path = path[:256]
		}
		changes["method"] = map[string]any{"new": e.HTTPMethod}
		changes["path"] = map[string]any{"new": path}
	case "admin.tenant.exited":
		changes["cause"] = map[string]any{"new": e.Cause}
	}
	ev.Changes, _ = json.Marshal(changes)
	return ev
}
