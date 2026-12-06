package inspect

import (
	"context"
	"fmt"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	rbacclient "k8s.io/client-go/kubernetes/typed/rbac/v1"

	"github.com/nvlannasik/nightjar/internal/mcpserver"
	"github.com/nvlannasik/nightjar/internal/mcpserver/tools/k8s"
)

// "What can this ServiceAccount do?", for `forbidden` / permission-denied RCA. Traces the SA
// through its Role/ClusterRole bindings to the actual rules. No SubjectAccessReview (that needs a
// privileged verb): it reads the bindings and roles the SA's own token can already see.

// subjectMatchesSA is whether a binding's subject list includes this SA.
func subjectMatchesSA(subjects []rbacv1.Subject, sa, namespace string) bool {
	for _, s := range subjects {
		ns := s.Namespace
		if ns == "" {
			ns = namespace
		}
		if s.Kind == "ServiceAccount" && s.Name == sa && ns == namespace {
			return true
		}
	}
	return false
}

type binding struct{ name, roleKind, roleName string }

type ruleRow struct {
	APIGroups []string `json:"apiGroups,omitzero"`
	Resources []string `json:"resources,omitzero"`
	Verbs     []string `json:"verbs,omitzero"`
}

type roleRules struct {
	Role  string `json:"role"`
	Via   string `json:"via"`
	Rules any    `json:"rules,omitzero"` // []ruleRow, or "(could not read role)"
}

type saPermissions struct {
	ServiceAccount string      `json:"serviceAccount"`
	BoundRoles     []string    `json:"boundRoles"`
	Rules          []roleRules `json:"rules"`
}

func saPermissionsTool(c *k8s.Clients) mcpserver.Tool {
	label := func(a mcpserver.Args) string {
		return fmt.Sprintf("Failed to get permissions for serviceaccount %s/%s", k8s.Namespace(a), a.Str("serviceaccount"))
	}
	return k8s.DefNSL(c, "k8s_get_sa_permissions", label, k8s.Path("/apis/rbac.authorization.k8s.io/v1", "rolebindings"), func(ctx context.Context, kc kubernetes.Interface, a mcpserver.Args) (any, error) {
		sa, ns := a.Str("serviceaccount"), k8s.Namespace(a)
		if sa == "" {
			return nil, &mcpserver.ValidationError{Msg: "serviceaccount: Too small: expected string to have >=1 characters"}
		}
		rbac := kc.RbacV1()
		rbs, err := rbac.RoleBindings(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		crbs, err := rbac.ClusterRoleBindings().List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		var bound []binding
		for _, rb := range rbs.Items {
			if subjectMatchesSA(rb.Subjects, sa, ns) {
				bound = append(bound, binding{rb.Name, rb.RoleRef.Kind, rb.RoleRef.Name})
			}
		}
		for _, crb := range crbs.Items {
			if subjectMatchesSA(crb.Subjects, sa, ns) {
				bound = append(bound, binding{crb.Name, crb.RoleRef.Kind, crb.RoleRef.Name})
			}
		}
		out := saPermissions{ServiceAccount: ns + "/" + sa, BoundRoles: []string{}, Rules: []roleRules{}}
		for _, b := range bound {
			out.BoundRoles = append(out.BoundRoles, b.roleKind+"/"+b.roleName)
			out.Rules = append(out.Rules, resolve(ctx, rbac, ns, b))
		}
		return out, nil
	})
}

// resolve reads a bound (Cluster)Role's rules, best-effort: a missing role isn't fatal.
func resolve(ctx context.Context, rbac rbacclient.RbacV1Interface, ns string, b binding) roleRules {
	out := roleRules{Role: b.roleKind + "/" + b.roleName, Via: b.name}
	var rules []rbacv1.PolicyRule
	var err error
	if b.roleKind == "ClusterRole" {
		var r *rbacv1.ClusterRole
		if r, err = rbac.ClusterRoles().Get(ctx, b.roleName, metav1.GetOptions{}); err == nil {
			rules = r.Rules
		}
	} else {
		var r *rbacv1.Role
		if r, err = rbac.Roles(ns).Get(ctx, b.roleName, metav1.GetOptions{}); err == nil {
			rules = r.Rules
		}
	}
	switch {
	case err != nil:
		out.Rules = "(could not read role)"
	case rules != nil:
		out.Rules = k8s.MapItems(rules, func(r *rbacv1.PolicyRule) ruleRow { return ruleRow{r.APIGroups, r.Resources, r.Verbs} })
	}
	return out
}
