package flagsmith

import (
	"context"
	"errors"
	"fmt"
	"sort"

	sdk "github.com/Flagsmith/flagsmith-go-client/v5"
	"github.com/Flagsmith/flagsmith-go-client/v5/flagengine/environments"
	"github.com/Flagsmith/flagsmith-go-client/v5/flagengine/features"
	"github.com/Flagsmith/flagsmith-go-client/v5/flagengine/segments"
)

func EvaluateOffline(ctx context.Context, client *sdk.Client, identifier string, traits map[string]any) (*EvalResult, error) {
	sdkTraits := transientTraits(traits)
	flags, err := client.GetIdentityFlags(ctx, identifier, sdkTraits)
	if err != nil {
		return nil, err
	}
	matches, err := client.GetIdentitySegments(identifier, sdkTraits)
	if err != nil {
		return nil, err
	}
	result := &EvalResult{Flags: make(map[string]FlagEval)}
	for _, flag := range flags.AllFlags() {
		result.Flags[flag.FeatureName] = flagEval(flag.Enabled, flag.Value)
	}
	for _, match := range matches {
		result.MatchedSegments = append(result.MatchedSegments, match.Name)
	}
	sort.Strings(result.MatchedSegments)
	return result, nil
}

// The SDK's environment mapper dereferences slice entries without checking for nulls.
func validateOfflineStates(env *environments.EnvironmentModel) error {
	if err := validateFeatureStates(env.FeatureStates); err != nil {
		return err
	}
	for _, segment := range env.Project.Segments {
		if segment == nil {
			return errors.New("offline environment has a null segment")
		}
		if err := validateFeatureStates(segment.FeatureStates); err != nil {
			return err
		}
		if err := validateSegmentRules(segment.Rules); err != nil {
			return err
		}
	}
	for _, identity := range env.IdentityOverrides {
		if identity == nil {
			return errors.New("offline environment has a null identity override")
		}
		if err := validateFeatureStates(identity.IdentityFeatures); err != nil {
			return err
		}
	}
	return nil
}

func validateFeatureStates(states []*features.FeatureStateModel) error {
	for _, state := range states {
		if state == nil || state.Feature == nil {
			return errors.New("offline environment has a state without a feature")
		}
		for _, variant := range state.MultivariateFeatureStateValues {
			if variant == nil || variant.MultivariateFeatureOption == nil {
				return fmt.Errorf("offline feature %q has a multivariate allocation without an option", state.Feature.Name)
			}
			if variant.PercentageAllocation < 0 || variant.PercentageAllocation > 100 {
				return fmt.Errorf("offline feature %q has an invalid multivariate percentage", state.Feature.Name)
			}
		}
	}
	return nil
}

func validateSegmentRules(rules []*segments.SegmentRuleModel) error {
	for _, rule := range rules {
		if rule == nil {
			return errors.New("offline environment has a null segment rule")
		}
		for _, condition := range rule.Conditions {
			if condition == nil {
				return errors.New("offline environment has a null segment condition")
			}
		}
		if err := validateSegmentRules(rule.Rules); err != nil {
			return err
		}
	}
	return nil
}
