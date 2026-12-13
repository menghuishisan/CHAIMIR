package sandbox

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var (
	capabilityNamePattern      = regexp.MustCompile(`^[a-z][a-z0-9]*(?:[./_-][a-z0-9]+)*$`)
	capabilityVersionPattern   = regexp.MustCompile(`^[1-9][0-9]{0,8}$`)
	capabilityOperationPattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9._:/-]{0,127}$`)
)

func (c CapabilityRef) String() string {
	return c.Name + "@" + c.Version + "[" + strings.Join(c.Operations, ",") + "]"
}

func (c CapabilityRef) validate() error {
	if len(c.Name) > 253 || !capabilityNamePattern.MatchString(c.Name) || !capabilityVersionPattern.MatchString(c.Version) {
		return fmt.Errorf("能力必须声明合法接口名和主版本: %s", c)
	}
	seen := make(map[string]struct{}, len(c.Operations))
	for _, operation := range c.Operations {
		if !capabilityOperationPattern.MatchString(operation) {
			return fmt.Errorf("能力 %s 的操作无效: %q", c.Name, operation)
		}
		if _, exists := seen[operation]; exists {
			return fmt.Errorf("能力 %s 的操作重复: %s", c.Name, operation)
		}
		seen[operation] = struct{}{}
	}
	return nil
}

func (c CapabilityRef) normalized() (CapabilityRef, error) {
	if err := c.validate(); err != nil {
		return CapabilityRef{}, err
	}
	c.Operations = slices.Clone(c.Operations)
	slices.Sort(c.Operations)
	return c, nil
}

// Supports requires the same interface version and every requested operation.
func (c CapabilityRef) Supports(required CapabilityRef) bool {
	return c.Name == required.Name && c.Version == required.Version &&
		!slices.ContainsFunc(required.Operations, func(operation string) bool { return !slices.Contains(c.Operations, operation) })
}

func providesCapability(provides []CapabilityRef, required CapabilityRef) bool {
	return slices.ContainsFunc(provides, func(provided CapabilityRef) bool { return provided.Supports(required) })
}

// Normalize validates and orders the interface sets before catalog persistence or freezing.
// It copies slices so checking one composition cannot mutate another caller's declarations.
func (c *CapabilityConstraints) Normalize() error {
	for _, group := range []*[]CapabilityRef{&c.Provides, &c.Requires, &c.Conflicts} {
		items := slices.Clone(*group)
		seen := make(map[string]struct{}, len(items))
		for index := range items {
			item := &items[index]
			value, err := item.normalized()
			if err != nil {
				return err
			}
			key := item.Name + "@" + item.Version
			if _, exists := seen[key]; exists {
				return fmt.Errorf("能力接口重复: %s", key)
			}
			seen[key] = struct{}{}
			*item = value
		}
		slices.SortFunc(items, func(a, b CapabilityRef) int {
			if order := strings.Compare(a.Name, b.Name); order != 0 {
				return order
			}
			return strings.Compare(a.Version, b.Version)
		})
		*group = items
	}
	return nil
}
