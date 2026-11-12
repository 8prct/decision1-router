package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	openRouterKeyName = "OPENROUTER_API_KEY"
	// jev-router's names for a TypeSafe key, in the order it reads them.
	jevKeyName      = "JEV_API_KEY"
	typeSafeKeyName = "TYPESAFE_API_KEY"
)

// ClassifierNames are the values a classifier choice may take.
var ClassifierNames = []string{"auto", "decision-1", "jev"}

// Keys are the classifier API keys found for this user.
type Keys struct {
	OpenRouter string
	TypeSafe   string
}

// LoadKeys finds the keys: process environment, then ~/.config/d1-router/env, then
// jev-router's own ~/.jev-router.env (TypeSafe keys only), so someone coming from jev-router
// needs no setup. A ./.env is deliberately not read: a cloned repository could ship one, and
// its key would then have every prompt classified under someone else's account.
func LoadKeys() Keys {
	home, _ := os.UserHomeDir()
	userEnv := filepath.Join(userDir(), "env")
	jevEnv := filepath.Join(home, ".jev-router.env")

	first := func(values ...string) string {
		for _, v := range values {
			if v != "" {
				return v
			}
		}
		return ""
	}
	return Keys{
		OpenRouter: first(os.Getenv(openRouterKeyName), keyFromFile(userEnv, openRouterKeyName)),
		TypeSafe: first(
			os.Getenv(jevKeyName), os.Getenv(typeSafeKeyName),
			keyFromFile(userEnv, jevKeyName, typeSafeKeyName),
			keyFromFile(jevEnv, jevKeyName, typeSafeKeyName),
		),
	}
}

// keyFromFile reads the first of the named variables that an env file sets, trying the
// names in order.
func keyFromFile(path string, names ...string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	found := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "export "))
		name, value, ok := strings.Cut(line, "=")
		name = strings.TrimSpace(name)
		if !ok || !slices.Contains(names, name) {
			continue
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		if _, seen := found[name]; !seen {
			found[name] = value
		}
	}
	for _, name := range names {
		if found[name] != "" {
			return found[name]
		}
	}
	return ""
}

// Target is the classifier a session will use: which model, where, and with which key.
type Target struct {
	Name     string // "decision-1" or "jev"
	Label    string // "Decision-1" or "Jev"
	Provider string // "OpenRouter" or "TypeSafe"
	Model    string
	Endpoint string
	Key      string
	KeyName  string // the variable the key is set with, for messages; never the key itself
}

// Choice returns the classifier the user asked for on this run: the flag if given, else
// D1_CLASSIFIER, else "" meaning the config decides.
func Choice(flag string) string {
	if flag != "" {
		return flag
	}
	return os.Getenv("D1_CLASSIFIER")
}

func normalise(choice string) string { return strings.ToLower(strings.TrimSpace(choice)) }

// ValidChoice reports whether a choice names a classifier, ignoring case and spaces.
func ValidChoice(choice string) bool {
	return slices.Contains(ClassifierNames, normalise(choice))
}

func invalidChoice(choice string) error {
	return fmt.Errorf("unknown classifier %q; choose one of %s", strings.TrimSpace(choice), strings.Join(ClassifierNames, ", "))
}

// Resolve picks the classifier from the user's choice and the keys they have. An empty
// choice falls back to classifier.use, and an empty setting means "auto". A key is only ever
// paired with the endpoint of the provider that issued it.
func (c *Config) Resolve(choice string, keys Keys) (Target, error) {
	if strings.TrimSpace(choice) == "" {
		choice = c.Classifier.Use
	}
	if strings.TrimSpace(choice) == "" {
		choice = "auto"
	}
	if !ValidChoice(choice) {
		return Target{}, invalidChoice(choice)
	}

	viaOpenRouter := func(name, label, model string) Target {
		return Target{
			Name: name, Label: label, Provider: "OpenRouter", Model: model,
			Endpoint: c.Classifier.OpenRouterEndpoint, Key: keys.OpenRouter, KeyName: openRouterKeyName,
		}
	}
	decision1 := viaOpenRouter("decision-1", "Decision-1", c.Classifier.Decision1Model)
	jevDirect := Target{
		Name: "jev", Label: "Jev", Provider: "TypeSafe", Model: c.Classifier.JevModel,
		Endpoint: c.Classifier.TypeSafeEndpoint, Key: keys.TypeSafe, KeyName: jevKeyName,
	}

	switch normalise(choice) {
	case "decision-1":
		if keys.OpenRouter == "" {
			return Target{}, errors.New("Decision-1 needs " + openRouterKeyName)
		}
		return decision1, nil
	case "jev":
		switch {
		case keys.TypeSafe != "":
			return jevDirect, nil
		case keys.OpenRouter != "":
			return viaOpenRouter("jev", "Jev", c.Classifier.JevOpenRouterModel), nil
		}
		return Target{}, fmt.Errorf("Jev needs %s (a TypeSafe key) or %s", jevKeyName, openRouterKeyName)
	}
	// auto
	switch {
	case keys.OpenRouter != "":
		return decision1, nil
	case keys.TypeSafe != "":
		return jevDirect, nil
	}
	return Target{}, fmt.Errorf("no classifier key found: set %s, or %s for Jev", openRouterKeyName, jevKeyName)
}
