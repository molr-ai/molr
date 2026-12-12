// Package api defines HTTP composition, explicit routes and safe error translation.
package api

import (
	"context"
	"net/http"
	"reflect"
	"time"

	"molr.ai/runtime/internal/agent"
	"molr.ai/runtime/internal/agent/model"
	"molr.ai/runtime/internal/agent/operation"
	"molr.ai/runtime/internal/agent/scheduler"
	"molr.ai/runtime/internal/audit"
	"molr.ai/runtime/internal/auth"
	"molr.ai/runtime/internal/business/assistant"
	"molr.ai/runtime/internal/business/dream"
	"molr.ai/runtime/internal/business/memory"
	"molr.ai/runtime/internal/business/plan"
	"molr.ai/runtime/internal/business/resource"
	"molr.ai/runtime/internal/business/schedule"
	"molr.ai/runtime/internal/business/settings"
	"molr.ai/runtime/internal/business/task"
	"molr.ai/runtime/internal/business/todo"
	"molr.ai/runtime/internal/business/watch"
	"molr.ai/runtime/internal/core"
	"molr.ai/runtime/internal/credential"
	"molr.ai/runtime/internal/debugtrace"
	"molr.ai/runtime/internal/im/conversation"
	"molr.ai/runtime/internal/im/realtime"
	"molr.ai/runtime/internal/policy"
	"molr.ai/runtime/internal/pricing"
	"molr.ai/runtime/internal/search"
	"molr.ai/runtime/internal/storage/files"
)

// Services is the owner-facing surface. It intentionally excludes bootstrap,
// raw credential access, Agent execution, arbitrary checkpoint mutation, provider bindings and repositories.
// Each service still rechecks policy; HTTP authentication is not sufficient.
type Services struct {
	Auth          auth.Service
	Browser       auth.BrowserGuard
	Audit         audit.Reader
	Assistants    assistant.Service
	Conversations conversation.Client
	Tasks         task.Service
	Todos         todo.Service
	Schedules     schedule.Service
	Watches       *watch.Service
	Resources     resource.Service
	Memories      memory.Service
	Settings      settings.Service
	Models        model.Catalog
	Credentials   credential.Manager
	Grants        policy.Grants
	Budget        policy.UsageReader
	Agent         agent.Observer
	Jobs          scheduler.Control
	Operations    operation.Control
	Search        search.Service
	Index         search.Maintenance
	Files         files.Service
	Realtime      realtime.Feed
	Exchange      pricing.ExchangeReader
	Debug         debugtrace.Control
	Dreams        dream.Service
	Plans         plan.Service
}

// Server uses configured TLS or a trusted proxy and applies authentication,
// CSRF, size/time/rate limits and origin checks before invoking services.
// Serve blocks until shutdown/context cancellation; Shutdown drains requests
// and closes SSE streams. Construction validates the complete fixed service composition.
type Server interface {
	Handler() http.Handler
	Serve(context.Context) error
	Shutdown(context.Context) error
}
type RequestInfo struct {
	ID            core.ID
	ClientAddress string
	Origin        string
	Secure        bool
}
type RateKey struct {
	Category string
	Account  string
	Address  string
}
type Allowance struct {
	Allowed    bool
	RetryAfter time.Duration
}

// RateLimiter failures deny access. Pre-auth login limits cannot rely on an
// authenticated account or trust unvalidated proxy source headers.
type RateLimiter interface {
	Allow(context.Context, RateKey) (Allowance, error)
}

// This allowlist is also the source of public, actionable fallback messages.
var publicReasons = map[core.Reason]string{
	core.NetworkPrivateAddressDenied:   "Runtime does not allow this private or loopback IP. Add the target IP to network.allowed_private_ips and restart Runtime.",
	core.NetworkHTTPNotAllowed:         "HTTP is not allowed for this address. Use HTTPS for public services. For private services, ask the deployment administrator to add the target IP to network.allowed_private_ips and restart Runtime.",
	core.NetworkDestinationProhibited:  "Runtime blocks this destination. Use a regular service address, not a cloud metadata, link-local, multicast, or unspecified address.",
	core.DirectoryAbsolutePathRequired: "Enter an absolute directory path or ~/ path on the sandbox machine, without repeated separators or . and .. segments.",
	core.DirectoryRelativePathRequired: "Enter a subdirectory relative to the selected directory, without repeated separators or . and .. segments. Leave empty for the whole directory.",
	core.DirectoryUnavailable:          "The directory does not exist or cannot be accessed. Check that it is on the sandbox machine and accessible to the service account.",
	core.DirectoryRequired:             "This path is not a directory. Select a folder.",
	core.DirectoryRootProhibited:       "The filesystem root cannot be connected. Select a specific folder.",
	core.DirectorySymlinkProhibited:    "The directory path contains a symbolic link. Enter the actual directory path.",
	core.DirectoryProtected:            "This directory overlaps protected program files, runtime data or assistant workspaces. Select another directory.",
	core.DirectoryOutsideScope:         "This directory is outside the sandbox’s allowed scope. Select an allowed directory or contact an administrator.",
	"pricing_refresh_failed":           "Model pricing could not be refreshed. The last valid prices are retained. Check the configured source and retry.",
	"pricing_rules_invalid":            "The model pricing configuration is invalid. The last valid prices are retained. Check the rule format and values.",
	"resource_not_disconnected":        "Disconnect this resource before deleting it.",
	"resource_has_grants":              "This resource still has active permissions. Revoke them before deleting it.",
	"network_target_unavailable":       "This network rule is no longer exposed by deployment.",
	"sandbox_compute_unavailable":      "Compute is unavailable. Check the sandbox status.",
	"storage_read_only":                "The directory is now read-only; its read/write connection cannot be restored.",
	"sandbox_offline":                  "The sandbox is offline. Check its connection.",
	"sandbox_disabled":                 "Enable this sandbox before continuing.",
	"grant_exists":                     "The assistant already has an active grant for this resource. Edit it in the assistant’s permissions.",
	"grant_changed":                    "The existing grant has changed. Review and edit the latest grant in the assistant’s permissions.",
	"permission_request_changed":       "This permission request has been resolved or changed. Close the dialog to check its latest state.",
	"permission_already_granted":       "An active grant already covers this request. No additional permission is needed.",
	"maintenance_busy":                 "Another maintenance task is running. Try again after it finishes.",
	"maintenance_not_cancellable":      "File commit or service restart is in progress and cannot be cancelled.",
	"maintenance_not_installed":        "Install this instance with molr-setup first.",
	"maintenance_runner_unavailable":   "Background maintenance is unavailable. Ask the installation owner to use molr-setup.",
	"maintenance_permission_denied":    "Ask the installation owner to check maintenance directory permissions.",
	"maintenance_admin_cli_required":   "System-wide updates require the installation owner to run the CLI on the host.",
	"maintenance_start_timeout":        "The maintenance worker has not acknowledged startup. Check task status before retrying.",
	"maintenance_invalid_request":      "Invalid maintenance request. Refresh the page and try again.",
	"component_externally_managed":     "These programs are managed by the administrator.",
	"component_platform_unsupported":   "No tested component package is available for this platform.",
	"sandbox_ssh_directory":            "Cannot read the Runtime account’s .ssh directory or configuration.",
	"sandbox_ssh_passphrase":           "This key needs a passphrase.",
	"sandbox_ssh_key_invalid":          "Cannot unlock this key. Check the file and passphrase.",
	"sandbox_ssh_host_changed":         "The SSH host key conflicts with the saved identity. Verify the target host.",
	"sandbox_ssh_unreachable":          "Cannot reach the SSH host. Check its address, port and network.",
	"plan_deleted":                     "This plan has been deleted.",
	"plan_has_dependents":              "Other plans depend on this plan. Remove those dependencies first.",
	"grant_already_used":               "This one-use authorization has been used. Create a new grant; editing cannot restore its use.",
}

// ErrorResponse contains only fixed messages, never raw wrapped errors or fields.
type ErrorResponse struct {
	Code      core.Code   `json:"code"`
	Message   string      `json:"message"`
	RequestID core.ID     `json:"request_id,omitempty"`
	Reason    core.Reason `json:"reason,omitempty"`
}

func PublicError(err error, requestID core.ID) (int, ErrorResponse) {
	code := core.CodeOf(err)
	status, message := http.StatusInternalServerError, "Internal server error"
	switch code {
	case core.InvalidArgument:
		status, message = http.StatusBadRequest, "Invalid request"
	case core.Unauthenticated:
		status, message = http.StatusUnauthorized, "Authentication required"
	case core.Forbidden:
		status, message = http.StatusForbidden, "Access denied"
	case core.NotFound:
		status, message = http.StatusNotFound, "Not found"
	case core.Conflict:
		status, message = http.StatusConflict, "Conflict"
	case core.FailedPrecondition:
		status, message = http.StatusConflict, "Precondition failed"
	case core.RateLimited:
		status, message = http.StatusTooManyRequests, "Too many requests"
	case core.BudgetExceeded:
		status, message = http.StatusForbidden, "Budget exceeded"
	case core.Unavailable:
		status, message = http.StatusServiceUnavailable, "Service unavailable"
	case core.Canceled:
		status, message = http.StatusRequestTimeout, "Request canceled"
	case core.DeadlineExceeded:
		status, message = http.StatusGatewayTimeout, "Request timed out"
	default:
		code = core.Internal
	}
	if requestID.Validate() != nil {
		requestID = ""
	}
	reason := core.ReasonOf(err)
	if detail, ok := publicReasons[reason]; ok {
		message = detail
	} else {
		reason = ""
	}
	return status, ErrorResponse{Code: code, Message: message, RequestID: requestID, Reason: reason}
}

// Validate rejects missing and typed-nil services before binding a listener.
func (s Services) Validate() error {
	value := reflect.ValueOf(s)
	typ := value.Type()
	for i := 0; i < value.NumField(); i++ {
		field := value.Field(i)
		if field.IsNil() {
			return core.Invalid("services."+typ.Field(i).Name, "required")
		}
		actual := field.Elem()
		switch actual.Kind() {
		case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
			if actual.IsNil() {
				return core.Invalid("services."+typ.Field(i).Name, "required")
			}
		}
	}
	return nil
}
