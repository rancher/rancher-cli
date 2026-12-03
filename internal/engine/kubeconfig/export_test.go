package kubeconfig

import (
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/token"
)

// UnknownUserRefusalMessageForTest is the message that refuses the
// kubeconfig for clusterID of profile, which records no Rancher user.
func UnknownUserRefusalMessageForTest(profile, clusterID string) string {
	err := unknownUserRefusal(profile, "", clusterID)
	if err == nil {
		return ""
	}
	return err.Error()
}

// NoStoredLoginNoticeForTest is the notice the kubeconfig for clusterID prints
// when no stored login answers for it.
func NoStoredLoginNoticeForTest(cfg *config.Config, dir, name, clusterID, serverID string) string {
	return lookupNotice(lookupCall{cfg: cfg, dir: dir, name: name, clusterID: clusterID, serverID: serverID}, token.StoredLogin{Outcome: token.LookupNone}).Marked()
}

// ReservedNameRefusalForTest is the message that refuses a --name auth
// get-token refuses.
func ReservedNameRefusalForTest(name, clusterID, serverURL string) string {
	err := reservedName(name, clusterID, serverURL, "", config.CASource{})
	if err == nil {
		return ""
	}
	return err.Error()
}
