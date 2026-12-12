package repofile

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// OIDC is org/org.yaml's oidc section. Each key is opt-in on its own: a
// key that is absent manages nothing (github-yaml does not read the live
// value), and a present one is authoritative.
type OIDC struct {
	// CustomProperties is oidc.custom_properties, the inclusion list the
	// org stack's REST step manages; CustomPropertiesSet reports the key.
	CustomProperties    []string
	CustomPropertiesSet bool
	// SubjectClaims is oidc.subject_claims, the org's subject claim
	// template; SubjectClaimsSet reports the key.
	SubjectClaims    []string
	SubjectClaimsSet bool
}

// OrgOIDC reads the oidc section of dir/org/org.yaml. A missing file, or
// one without the section, is the zero OIDC (nothing opted in); validate
// reports a malformed one.
func OrgOIDC(dir string) (OIDC, error) {
	p := filepath.Join(dir, "org", "org.yaml")
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return OIDC{}, nil
	}
	if err != nil {
		return OIDC{}, err
	}
	var doc struct {
		OIDC map[string]yaml.Node `yaml:"oidc"`
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return OIDC{}, fmt.Errorf("%s: %w", p, err)
	}
	var o OIDC
	if n, ok := doc.OIDC["custom_properties"]; ok {
		o.CustomPropertiesSet = true
		if err := n.Decode(&o.CustomProperties); err != nil {
			return OIDC{}, fmt.Errorf("%s: oidc.custom_properties: %w", p, err)
		}
		if o.CustomProperties == nil {
			o.CustomProperties = []string{}
		}
	}
	if n, ok := doc.OIDC["subject_claims"]; ok {
		o.SubjectClaimsSet = true
		if err := n.Decode(&o.SubjectClaims); err != nil {
			return OIDC{}, fmt.Errorf("%s: oidc.subject_claims: %w", p, err)
		}
	}
	return o, nil
}
