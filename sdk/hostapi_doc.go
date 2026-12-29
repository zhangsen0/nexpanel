package sdk

import (
	"fmt"
	"strings"
)

// RenderHostAPIDoc renders a concise Markdown reference from the embedded Host
// API schema. The committed sdk/host_api.md file is produced from this
// function so the documentation cannot drift from the schema.
func RenderHostAPIDoc() string {
	s := MustHostAPISchema()
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", s.Title)
	fmt.Fprintf(&b, "%s\n\n", s.Description)
	fmt.Fprintf(&b, "Schema version %d, Host API version %s.\n\n", s.SchemaVersion, s.APIVersion)
	b.WriteString("> Generated from `sdk/host-api.schema.json`. Do not edit by hand.\n\n")

	b.WriteString("## Host calls\n\n")
	b.WriteString("| Call | Signature | Description |\n|---|---|---|\n")
	for _, c := range s.CallForms {
		fmt.Fprintf(&b, "| `%s` | `%s` | %s |\n", c.Name, c.Signature, c.Description)
	}
	b.WriteString("\n")

	b.WriteString("## Permissions\n\n")
	fmt.Fprintf(&b, "%s\n\n", s.Permissions.Note)
	b.WriteString("| Risk | Meaning |\n|---|---|\n")
	for _, k := range []string{"low", "medium", "high"} {
		if v, ok := s.Permissions.RiskLevels[k]; ok {
			fmt.Fprintf(&b, "| %s | %s |\n", k, v)
		}
	}
	b.WriteString("\n")

	b.WriteString("## Capability summary\n\n")
	b.WriteString("| Capability | Risk | Confirmation | Provider | Platforms | Operations |\n|---|---|---|---|---|---|\n")
	for _, c := range s.Capabilities {
		ops := make([]string, 0, len(c.Operations))
		for _, op := range c.Operations {
			ops = append(ops, "`"+op.Name+"`")
		}
		provider := ""
		if c.Provider {
			provider = "plugin"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %t | %s | %s | %s |\n",
			c.ID, c.Risk, c.RequiresConfirmation, provider, strings.Join(c.Platforms, ", "), strings.Join(ops, " "))
	}
	b.WriteString("\n")

	b.WriteString("## Capability details\n\n")
	for _, c := range s.Capabilities {
		fmt.Fprintf(&b, "### `%s`\n\n", c.ID)
		if c.Provider {
			b.WriteString("Provided by: plugin\n\n")
		}
		fmt.Fprintf(&b, "%s\n\n", c.Title)
		fmt.Fprintf(&b, "%s\n\n", c.Description)
		fmt.Fprintf(&b, "- Risk: **%s**\n", c.Risk)
		fmt.Fprintf(&b, "- Requires confirmation: `%t`\n", c.RequiresConfirmation)
		fmt.Fprintf(&b, "- Platforms: `%s`\n\n", strings.Join(c.Platforms, "`, `"))
		b.WriteString("Operations:\n\n")
		for _, op := range c.Operations {
			fmt.Fprintf(&b, "- `%s` — %s\n", op.Name, op.Description)
			if len(op.ExampleArgs) > 0 {
				fmt.Fprintf(&b, "  - Example args: `%s`\n", string(op.ExampleArgs))
			}
			if len(op.Errors) > 0 {
				fmt.Fprintf(&b, "  - Errors: `%s`\n", strings.Join(op.Errors, "`, `"))
			}
		}
		b.WriteString("\n")
		if len(c.Examples) > 0 {
			b.WriteString("Example:\n\n```text\n")
			for _, ex := range c.Examples {
				b.WriteString(ex + "\n")
			}
			b.WriteString("```\n\n")
		}
	}
	return b.String()
}
