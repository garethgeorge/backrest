package migrations

import (
	"strings"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/secret"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

var legacyExpandedFields = map[protoreflect.FullName]bool{
	"v1.Repo.uri":   true,
	"v1.Repo.env":   true,
	"v1.Repo.flags": true,
}

// migration007EscapeSecrets preserves backwards compatibility with v6 configs
// when unified ${VAR} / ${file:/path} / $${ secret expansion is enabled across
// allow_secret_expansion fields.
//
// Legacy env-expanded fields (Repo.uri, Repo.env, Repo.flags) preserve valid
// ${VAR} references (preserving preceding "$" chars via dollar-parity escaping
// before "{") while escaping sequences that previously stayed literal
// (${file:...}, empty ${}, unclosed ${, nested $/brace). All other newly
// expanded fields escape every "$" run immediately before "{" by doubling the
// "$" count so literal sequences round-trip under dollar-parity escaping.
var migration007EscapeSecrets = func(config *v1.Config) error {
	if config == nil {
		return nil
	}
	escapeSecretsInMessage(config.ProtoReflect())
	return nil
}

func escapeSecretsInMessage(msg protoreflect.Message) {
	fields := msg.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if !msg.Has(fd) {
			continue
		}
		v := msg.Get(fd)

		if allowSecretExpansion(fd) {
			isLegacy := legacyExpandedFields[fd.FullName()]
			if fd.IsList() && fd.Kind() == protoreflect.StringKind {
				list := v.List()
				for j := 0; j < list.Len(); j++ {
					raw := list.Get(j).String()
					escaped := escapeFieldValue(raw, isLegacy)
					if escaped != raw {
						list.Set(j, protoreflect.ValueOfString(escaped))
					}
				}
			} else if !fd.IsList() && !fd.IsMap() && fd.Kind() == protoreflect.StringKind {
				raw := v.String()
				escaped := escapeFieldValue(raw, isLegacy)
				if escaped != raw {
					msg.Set(fd, protoreflect.ValueOfString(escaped))
				}
			}
		}

		if fd.IsMap() || fd.Message() == nil {
			continue
		}

		if fd.IsList() {
			list := v.List()
			for j := 0; j < list.Len(); j++ {
				escapeSecretsInMessage(list.Get(j).Message())
			}
		} else {
			escapeSecretsInMessage(v.Message())
		}
	}
}

func allowSecretExpansion(fd protoreflect.FieldDescriptor) bool {
	opts := fd.Options()
	if opts == nil || !proto.HasExtension(opts, v1.E_FieldMeta) {
		return false
	}
	meta, _ := proto.GetExtension(opts, v1.E_FieldMeta).(*v1.FieldMeta)
	return meta.GetAllowSecretExpansion()
}

func escapeFieldValue(s string, legacyEnvExpanded bool) string {
	if !strings.Contains(s, "${") {
		return s
	}

	var out strings.Builder
	out.Grow(len(s))

	for i := 0; i < len(s); {
		if s[i] != '$' {
			out.WriteByte(s[i])
			i++
			continue
		}
		count, beforeBrace := secret.ScanDollarRun(s, i)
		j := i + count
		if !beforeBrace {
			out.WriteString(s[i:j])
			i = j
			continue
		}
		if legacyEnvExpanded {
			if relClose := strings.IndexByte(s[j+1:], '}'); relClose >= 0 {
				if secret.IsValidVarName(s[j+1 : j+1+relClose]) {
					out.WriteString(strings.Repeat("$", count*2-1))
					out.WriteString(s[j : j+2+relClose])
					i = j + 2 + relClose
					continue
				}
			}
		}
		out.WriteString(strings.Repeat("$", count*2))
		out.WriteByte('{')
		i = j + 1
	}

	return out.String()
}
