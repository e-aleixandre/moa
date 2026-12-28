package serve

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// The watch tool: a remote agent's "tell me when…". Rules and webhooks are
// the engine's (remote_watch.go), not a Serve route: Settings administers
// the same objects through the owner-only /api/remote-mcp routes.

func watchTool() remoteToolSpec {
	return remoteToolSpec{
		name: "watch", title: "Watch and notify", defaultAction: "list",
		description: "Get told when something happens in moa: moa POSTs a short JSON alert (ids and a one-line hint, never a transcript) to a webhook, such as a Grok routine trigger or any https receiver, signed or authenticated with the webhook's secret, if it has one (see signature). " +
			"create: events (session.done, session.failed, session.needs_input, for_you.waiting, for_you.news, task.done, task.comment); optional session_id or owner_id (session and for_you events) or task_id (task events); once (fire one time); ttl (e.g. 2h, 7d); webhook_id (the default webhook if left out); note (sent back in every alert). " +
			"list: watches and webhooks with their last delivery. delete: watch_id. test: send a test alert now to a watch's webhook (watch_id) or to a webhook (webhook_id). " +
			"add_webhook: url (https, public), name, secret, signature (how the secret is sent: \"moa\" X-Moa-Signature, the default; \"github\" X-Hub-Signature-256; \"standard\" Standard Webhooks webhook-id/webhook-timestamp/webhook-signature; \"bearer\" Authorization: Bearer <secret>), headers (extra static headers, e.g. {\"X-Api-Key\": \"…\"}; not Authorization when signature is bearer), default. If the receiver answers 401 to a moa signature, add the webhook again with signature \"bearer\", \"github\" or \"standard\", whichever it documents. delete_webhook: webhook_id, with the watches that use it. " +
			"Watches fire only while this connection is approved and Remote control is on.",
		props: `"events": {"type": "array", "items": {"type": "string", "enum": ["session.done", "session.failed", "session.needs_input", "for_you.waiting", "for_you.news", "task.done", "task.comment"]}, "description": "create: what to be told about"},
"session_id": {"type": "string", "description": "create: only this session"},
"owner_id": {"type": "string", "description": "create: only this owner's conversation and its project's sessions"},
"task_id": {"type": "integer", "description": "create: only this task"},
"once": {"type": "boolean", "description": "create: fire one time, then stop"},
"ttl": {"type": "string", "description": "create: stop after this long, e.g. 30m, 24h, 7d"},
"note": {"type": "string", "description": "create: a label sent back in every alert"},
"watch_id": {"type": "string", "description": "delete, test"},
"webhook_id": {"type": "string", "description": "create, test, delete_webhook"},
"url": {"type": "string", "description": "add_webhook: https URL to POST to"},
"name": {"type": "string", "description": "add_webhook: a short name"},
"secret": {"type": "string", "description": "add_webhook: the shared secret; with no secret nothing is signed"},
"signature": {"type": "string", "enum": ["moa", "github", "standard", "bearer"], "description": "add_webhook: how the secret authenticates each alert. moa (default): X-Moa-Signature. github: X-Hub-Signature-256 (HMAC-SHA256 of the body). standard: Standard Webhooks (a whsec_ secret is base64). bearer: Authorization: Bearer <secret>"},
"headers": {"type": "object", "additionalProperties": {"type": "string"}, "description": "add_webhook: extra headers to send"},
"default": {"type": "boolean", "description": "add_webhook: use it when a watch names no webhook"}`,
		actions: map[string]remoteAction{
			"list": func(c *remoteCall, _ remoteArgs) (any, error) {
				hooks, watches := c.rm.watches.views()
				return map[string]any{"watches": watches, "webhooks": hooks}, nil
			},
			"create": func(c *remoteCall, a remoteArgs) (any, error) {
				in, err := watchInput(a)
				if err != nil {
					return nil, err
				}
				return c.rm.watches.createWatch(in, c.id)
			},
			"delete": func(c *remoteCall, a remoteArgs) (any, error) {
				id, err := a.need("watch_id")
				if err != nil {
					return nil, err
				}
				if err := c.rm.watches.deleteWatch(id); err != nil {
					return nil, err
				}
				return map[string]any{"deleted": id}, nil
			},
			"test": func(c *remoteCall, a remoteArgs) (any, error) {
				watchID, webhookID := a.str("watch_id"), a.str("webhook_id")
				if watchID == "" && webhookID == "" {
					return nil, errors.New("watch_id or webhook_id is required")
				}
				return c.rm.watches.test(c.ctx, watchID, webhookID, c.id.ClientID)
			},
			"add_webhook": func(c *remoteCall, a remoteArgs) (any, error) {
				in := remoteWebhookInput{Name: a.str("name"), Secret: a.str("secret"), Signature: a.str("signature")}
				var err error
				if in.URL, err = a.need("url"); err != nil {
					return nil, err
				}
				in.Default, _ = a["default"].(bool)
				if raw, ok := a["headers"]; ok && raw != nil {
					obj, ok := raw.(map[string]any)
					if !ok {
						return nil, errors.New("headers must be an object of strings")
					}
					in.Headers = map[string]string{}
					for k, v := range obj {
						s, ok := v.(string)
						if !ok {
							return nil, fmt.Errorf("header %s must be a string", k)
						}
						in.Headers[k] = s
					}
				}
				return c.rm.watches.addWebhook(in, c.id)
			},
			"delete_webhook": func(c *remoteCall, a remoteArgs) (any, error) {
				id, err := a.need("webhook_id")
				if err != nil {
					return nil, err
				}
				if err := c.rm.watches.deleteWebhook(id, nil); err != nil {
					return nil, err
				}
				return map[string]any{"deleted": id}, nil
			},
		},
	}
}

func watchInput(a remoteArgs) (remoteWatchInput, error) {
	in := remoteWatchInput{
		SessionID: a.str("session_id"), OwnerID: a.str("owner_id"),
		WebhookID: a.str("webhook_id"), Note: a.str("note"),
	}
	in.Once, _ = a["once"].(bool)
	switch v := a["events"].(type) {
	case []any:
		for _, e := range v {
			s, ok := e.(string)
			if !ok {
				return in, errors.New("events must be strings")
			}
			in.Events = append(in.Events, s)
		}
	case string:
		for _, e := range strings.Split(v, ",") {
			if e = strings.TrimSpace(e); e != "" {
				in.Events = append(in.Events, e)
			}
		}
	}
	if raw := a.str("task_id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			return in, errors.New("task_id must be a task number")
		}
		in.TaskID = id
	}
	if raw := a.str("ttl"); raw != "" {
		ttl, err := parseWatchTTL(raw)
		if err != nil {
			return in, err
		}
		in.TTL = ttl
	}
	return in, nil
}

// parseWatchTTL reads a Go duration, a number of days ("7d") or a bare
// number of seconds.
func parseWatchTTL(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	var d time.Duration
	var err error
	switch {
	case strings.HasSuffix(raw, "d"):
		var days float64
		days, err = strconv.ParseFloat(strings.TrimSuffix(raw, "d"), 64)
		d = time.Duration(days * float64(24*time.Hour))
	default:
		if secs, perr := strconv.ParseFloat(raw, 64); perr == nil {
			d = time.Duration(secs * float64(time.Second))
		} else {
			d, err = time.ParseDuration(raw)
		}
	}
	if err != nil || d < time.Minute || d > remoteWatchMaxTTL {
		return 0, fmt.Errorf("ttl must be between 1m and %dd, like 30m, 24h or 7d", int(remoteWatchMaxTTL/(24*time.Hour)))
	}
	return d, nil
}
