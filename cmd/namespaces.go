package cmd

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	"k8s.io/apimachinery/pkg/util/validation"
)

// An omitted scope watches all namespaces. Reject explicitly empty scopes and
// malformed names before Viper can coerce them into a different watch scope.
func bindWatchNamespaces(v *viper.Viper, flags *pflag.FlagSet) error {
	const key = "watch-namespaces"
	raw := v.Get(key)
	env, hasEnv := os.LookupEnv("KMP_WATCH_NAMESPACES")
	switch {
	case flags.Changed(key):
		names, err := flags.GetStringSlice(key)
		if err != nil {
			return err
		}
		raw = names
	case hasEnv:
		raw = env
	case raw == nil && !slices.Contains(v.AllKeys(), key):
		return nil
	}

	var names []string
	switch value := raw.(type) {
	case []string:
		names = value
	case string:
		names = strings.Split(value, ",")
	case []any:
		for _, item := range value {
			name, ok := item.(string)
			if !ok {
				return errors.New("watch-namespaces must contain only namespace names")
			}
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return errors.New("watch-namespaces requires at least one namespace")
	}
	for i, name := range names {
		name = strings.TrimSpace(name)
		if errs := validation.IsDNS1123Label(name); len(errs) > 0 {
			return fmt.Errorf("invalid namespace %q in watch-namespaces: %s", name, strings.Join(errs, ", "))
		}
		names[i] = name
	}
	v.Set(key, names)
	return nil
}
