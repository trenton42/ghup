package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/alecthomas/kong"
)

// CompletionCmd generates shell tab completion scripts.
type CompletionCmd struct {
	Shell string `arg:"" enum:"bash,zsh,fish" help:"Target shell (bash, zsh, fish)"`
}

func (c *CompletionCmd) Run(g *Globals) error {
	model := g.Model
	if model == nil {
		parser, err := kong.New(&CLI{},
			kong.Name("ghup"),
			kong.Description("GitHub Releases raw binary updater for Linux"),
		)
		if err != nil {
			return err
		}
		model = parser.Model
	}
	return GenerateCompletion(model, c.Shell, g.UI.Out)
}

// CompleteCmd is a hidden helper invoked by shell completion scripts to provide dynamic values.
type CompleteCmd struct {
	Kind string `arg:"" enum:"apps" help:"Completion target kind"`
}

func (c *CompleteCmd) Run(g *Globals) error {
	if c.Kind != "apps" {
		return nil
	}
	// Fail silently so missing/invalid config never breaks the user's shell prompt.
	cfg, _, err := resolveConfig(g.Config)
	if err != nil {
		return nil
	}
	for _, app := range cfg.Apps {
		fmt.Fprintln(g.UI.Out, app.Name)
	}
	return nil
}

type flagSpec struct {
	Name       string
	Short      rune
	Help       string
	TakesValue bool
	IsPath     bool
}

type cmdSpec struct {
	Name            string
	Aliases         []string
	Help            string
	Flags           []flagSpec
	CompleteApps    bool
	PositionalEnums []string
}

func (c cmdSpec) allNames() []string {
	names := make([]string, 0, 1+len(c.Aliases))
	names = append(names, c.Name)
	names = append(names, c.Aliases...)
	return names
}

type completionModel struct {
	GlobalFlags []flagSpec
	Commands    []cmdSpec
}

func isPathFlag(f *kong.Flag) bool {
	if f.Tag != nil {
		switch f.Tag.Type {
		case "path", "existingfile", "existingdir":
			return true
		}
	}
	return f.Name == "stew-file"
}

func collectFlags(flags []*kong.Flag) []flagSpec {
	seen := make(map[string]bool, len(flags))
	var out []flagSpec
	for _, f := range flags {
		if f.Hidden || seen[f.Name] {
			continue
		}
		seen[f.Name] = true
		out = append(out, flagSpec{
			Name:       f.Name,
			Short:      f.Short,
			Help:       f.Help,
			TakesValue: !f.IsBool() && !f.IsCounter(),
			IsPath:     isPathFlag(f),
		})
	}
	return out
}

func buildCompletionModel(app *kong.Application) completionModel {
	m := completionModel{
		GlobalFlags: collectFlags(app.Flags),
	}

	for _, child := range app.Children {
		if child.Type != kong.CommandNode || child.Hidden {
			continue
		}
		spec := cmdSpec{
			Name:    child.Name,
			Aliases: append([]string(nil), child.Aliases...),
			Help:    child.Help,
			Flags:   collectFlags(child.Flags),
		}
		for _, pos := range child.Positional {
			if pos.Name == "names" || pos.Name == "name" {
				spec.CompleteApps = true
			} else if enums := pos.EnumSlice(); len(enums) > 0 {
				spec.PositionalEnums = enums
			}
		}
		m.Commands = append(m.Commands, spec)
	}
	return m
}

// GenerateCompletion writes a shell completion script for the given Kong application model.
func GenerateCompletion(app *kong.Application, shell string, out io.Writer) error {
	if app == nil {
		return fmt.Errorf("missing CLI model")
	}
	model := buildCompletionModel(app)

	switch shell {
	case "bash":
		_, err := io.WriteString(out, renderBashCompletion(model))
		return err
	case "zsh":
		_, err := io.WriteString(out, renderZshCompletion(model))
		return err
	case "fish":
		_, err := io.WriteString(out, renderFishCompletion(model))
		return err
	default:
		return fmt.Errorf("unsupported shell %q (expected bash, zsh, or fish)", shell)
	}
}

func flagWordTokens(flags []flagSpec) []string {
	var tokens []string
	for _, f := range flags {
		if f.Short != 0 {
			tokens = append(tokens, "-"+string(f.Short))
		}
		tokens = append(tokens, "--"+f.Name)
	}
	return tokens
}

func allValueFlags(m completionModel) (pathFlags []string, otherValueFlags []string) {
	seen := make(map[string]bool)
	add := func(f flagSpec) {
		if !f.TakesValue {
			return
		}
		var tokens []string
		if f.Short != 0 {
			tokens = append(tokens, "-"+string(f.Short))
		}
		tokens = append(tokens, "--"+f.Name)
		for _, t := range tokens {
			if seen[t] {
				continue
			}
			seen[t] = true
			if f.IsPath {
				pathFlags = append(pathFlags, t)
			} else {
				otherValueFlags = append(otherValueFlags, t)
			}
		}
	}
	for _, f := range m.GlobalFlags {
		add(f)
	}
	for _, cmd := range m.Commands {
		for _, f := range cmd.Flags {
			add(f)
		}
	}
	return pathFlags, otherValueFlags
}

func renderBashCompletion(m completionModel) string {
	var b strings.Builder

	globalWords := strings.Join(flagWordTokens(m.GlobalFlags), " ")
	var cmdWords []string
	for _, cmd := range m.Commands {
		cmdWords = append(cmdWords, cmd.allNames()...)
	}
	pathFlags, otherValueFlags := allValueFlags(m)
	allValFlags := append(append([]string(nil), pathFlags...), otherValueFlags...)

	b.WriteString(`# bash completion for ghup -*- shell-script -*-

_ghup() {
    local cur prev words cword
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev=""
    if (( COMP_CWORD > 0 )); then
        prev="${COMP_WORDS[COMP_CWORD-1]}"
    fi

    local -a cfg_args=()
    local cmd=""
    local i=1
    while (( i < COMP_CWORD )); do
        local word="${COMP_WORDS[i]}"
        case "$word" in
            -c|--config)
                if (( i + 1 < COMP_CWORD )); then
                    cfg_args=(--config "${COMP_WORDS[i+1]}")
                fi
                (( i += 2 ))
                continue
                ;;
            --config=*)
                cfg_args=(--config "${word#--config=}")
                (( i++ ))
                continue
                ;;
`)
	if len(allValFlags) > 0 {
		fmt.Fprintf(&b, "            %s)\n                (( i += 2 ))\n                continue\n                ;;\n",
			strings.Join(allValFlags, "|"))
	}
	b.WriteString(`            --*=*)
                (( i++ ))
                continue
                ;;
            -*)
                (( i++ ))
                continue
                ;;
            *)
                if [[ -z "$cmd" ]]; then
                    cmd="$word"
                fi
                (( i++ ))
                ;;
        esac
    done

    case "$cur" in
`)
	for _, pf := range pathFlags {
		if strings.HasPrefix(pf, "--") {
			fmt.Fprintf(&b, "        %s=*)\n            local val=\"${cur#*=}\"\n            type compopt >/dev/null 2>&1 && compopt -o filenames\n            COMPREPLY=( $(compgen -f -- \"$val\") )\n            return 0\n            ;;\n", pf)
		}
	}
	b.WriteString(`        --*=*)
            COMPREPLY=()
            return 0
            ;;
    esac

    case "$prev" in
`)
	if len(pathFlags) > 0 {
		fmt.Fprintf(&b, "        %s)\n            type compopt >/dev/null 2>&1 && compopt -o filenames\n            COMPREPLY=( $(compgen -f -- \"$cur\") )\n            return 0\n            ;;\n",
			strings.Join(pathFlags, "|"))
	}
	if len(otherValueFlags) > 0 {
		fmt.Fprintf(&b, "        %s)\n            COMPREPLY=()\n            return 0\n            ;;\n",
			strings.Join(otherValueFlags, "|"))
	}
	fmt.Fprintf(&b, `    esac

    local global_flags=%q
    local commands=%q

    if [[ -z "$cmd" ]]; then
        if [[ "$cur" == -* ]]; then
            COMPREPLY=( $(compgen -W "$global_flags" -- "$cur") )
        else
            COMPREPLY=( $(compgen -W "$commands" -- "$cur") )
        fi
        return 0
    fi

    case "$cmd" in
`, globalWords, strings.Join(cmdWords, " "))

	for _, cmd := range m.Commands {
		cmdFlags := strings.Join(flagWordTokens(cmd.Flags), " ")
		fmt.Fprintf(&b, "        %s)\n", strings.Join(cmd.allNames(), "|"))
		fmt.Fprintf(&b, "            if [[ \"$cur\" == -* ]]; then\n")
		fmt.Fprintf(&b, "                COMPREPLY=( $(compgen -W %q -- \"$cur\") )\n", strings.TrimSpace(cmdFlags+" "+globalWords))
		fmt.Fprintf(&b, "                return 0\n")
		fmt.Fprintf(&b, "            fi\n")
		if cmd.CompleteApps {
			b.WriteString(`            local apps
            apps="$(ghup "${cfg_args[@]}" __complete apps 2>/dev/null)"
            COMPREPLY=( $(compgen -W "$apps" -- "$cur") )
`)
		} else if len(cmd.PositionalEnums) > 0 {
			fmt.Fprintf(&b, "            COMPREPLY=( $(compgen -W %q -- \"$cur\") )\n", strings.Join(cmd.PositionalEnums, " "))
		} else {
			b.WriteString("            COMPREPLY=()\n")
		}
		b.WriteString("            return 0\n            ;;\n")
	}

	b.WriteString(`    esac
}

complete -F _ghup ghup
`)
	return b.String()
}

func escapeZshSingleQuoted(s string) string {
	return strings.ReplaceAll(s, "'", `'\''`)
}

func escapeZshArgHelp(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "[", `\[`)
	s = strings.ReplaceAll(s, "]", `\]`)
	s = strings.ReplaceAll(s, ":", `\:`)
	return escapeZshSingleQuoted(s)
}

func zshFlagSpecs(flags []flagSpec) []string {
	var specs []string
	for _, f := range flags {
		help := escapeZshArgHelp(f.Help)
		action := ""
		if f.TakesValue {
			if f.IsPath {
				action = fmt.Sprintf(":%s:_files", f.Name)
			} else {
				action = fmt.Sprintf(":%s: ", f.Name)
			}
		}
		if f.Short != 0 {
			shortOpt := "-" + string(f.Short)
			longOpt := "--" + f.Name
			specs = append(specs, fmt.Sprintf("'(%s %s)'{%s,%s}'[%s]%s'",
				shortOpt, longOpt, shortOpt, longOpt, help, action))
		} else {
			specs = append(specs, fmt.Sprintf("'--%s[%s]%s'", f.Name, help, action))
		}
	}
	return specs
}

func renderZshCompletion(m completionModel) string {
	var b strings.Builder

	b.WriteString(`#compdef ghup

_ghup_apps() {
    local -a apps expl
    apps=(${(f)"$(ghup "${_ghup_cfg_args[@]}" __complete apps 2>/dev/null)"})
    if (( ${#apps} )); then
        _wanted apps expl 'app name' compadd -a apps
    fi
}

_ghup() {
    local -a _ghup_cfg_args
    local i=2
    while (( i < CURRENT )); do
        case "${words[i]}" in
            -c|--config)
                if (( i + 1 < CURRENT )); then
                    _ghup_cfg_args=(--config "${words[i+1]}")
                fi
                (( i += 2 ))
                ;;
            --config=*)
                _ghup_cfg_args=(--config "${words[i]#--config=}")
                (( i++ ))
                ;;
            *)
                (( i++ ))
                ;;
        esac
    done

    local context state state_descr line
    typeset -A opt_args

    _arguments -C \
`)

	globalSpecs := zshFlagSpecs(m.GlobalFlags)
	for _, spec := range globalSpecs {
		fmt.Fprintf(&b, "        %s \\\n", spec)
	}
	b.WriteString(`        '1:command:->cmds' \
        '*::arg:->args'

    case "$state" in
        cmds)
            local -a commands
            commands=(
`)
	for _, cmd := range m.Commands {
		fmt.Fprintf(&b, "                '%s:%s'\n", cmd.Name, escapeZshSingleQuoted(cmd.Help))
		for _, alias := range cmd.Aliases {
			desc := fmt.Sprintf("Alias for %s", cmd.Name)
			if cmd.Help != "" {
				desc = fmt.Sprintf("%s (%s)", cmd.Help, desc)
			}
			fmt.Fprintf(&b, "                '%s:%s'\n", alias, escapeZshSingleQuoted(desc))
		}
	}
	b.WriteString(`            )
            _describe -t commands 'ghup command' commands
            ;;
        args)
            case "$line[1]" in
`)
	for _, cmd := range m.Commands {
		fmt.Fprintf(&b, "                %s)\n", strings.Join(cmd.allNames(), "|"))
		cmdSpecs := append(zshFlagSpecs(cmd.Flags), globalSpecs...)
		if cmd.CompleteApps {
			cmdSpecs = append(cmdSpecs, "'*:app name:_ghup_apps'")
		} else if len(cmd.PositionalEnums) > 0 {
			cmdSpecs = append(cmdSpecs, fmt.Sprintf("'1:shell:(%s)'", strings.Join(cmd.PositionalEnums, " ")))
		}
		b.WriteString("                    _arguments \\\n")
		for idx, spec := range cmdSpecs {
			sep := " \\"
			if idx == len(cmdSpecs)-1 {
				sep = ""
			}
			fmt.Fprintf(&b, "                        %s%s\n", spec, sep)
		}
		b.WriteString("                    ;;\n")
	}
	b.WriteString(`            esac
            ;;
    esac
}

if [ "$funcstack[1]" = "_ghup" ]; then
    _ghup "$@"
else
    (( $+functions[compdef] )) && compdef _ghup ghup
fi
`)
	return b.String()
}

func escapeFishSingleQuoted(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, "'", `\'`)
}

func fishFlagCompletion(cond string, f flagSpec) string {
	var parts []string
	parts = append(parts, "complete -c ghup")
	if cond != "" {
		parts = append(parts, fmt.Sprintf("-n '%s'", cond))
	}
	if f.Short != 0 {
		parts = append(parts, fmt.Sprintf("-s %c", f.Short))
	}
	parts = append(parts, fmt.Sprintf("-l %s", f.Name))
	if f.TakesValue {
		if f.IsPath {
			parts = append(parts, "-r -F")
		} else {
			parts = append(parts, "-r -f")
		}
	} else if !f.IsPath {
		parts = append(parts, "-f")
	}
	if f.Help != "" {
		parts = append(parts, fmt.Sprintf("-d '%s'", escapeFishSingleQuoted(f.Help)))
	}
	return strings.Join(parts, " ")
}

func renderFishCompletion(m completionModel) string {
	var b strings.Builder

	var allCmds []string
	for _, cmd := range m.Commands {
		allCmds = append(allCmds, cmd.allNames()...)
	}

	b.WriteString("# fish completion for ghup -*- shell-script -*-\n\n")
	b.WriteString("complete -c ghup -e\n\n")

	fmt.Fprintf(&b, `function __ghup_needs_command
    set -l cmd (commandline -opc)
    if test (count $cmd) -eq 1
        return 0
    end
    set -l subcommands %s
    for word in $cmd[2..-1]
        if contains -- $word $subcommands
            return 1
        end
    end
    return 0
end

function __ghup_using_command
    set -l cmd (commandline -opc)
    for word in $cmd[2..-1]
        if contains -- $word $argv
            return 0
        end
    end
    return 1
end

function __ghup_apps
    set -l cmd (commandline -opc)
    set -l cfg_args
    set -l i 2
    while test $i -le (count $cmd)
        switch $cmd[$i]
            case -c --config
                set -l next (math $i + 1)
                if test $next -le (count $cmd)
                    set cfg_args --config $cmd[$next]
                end
                set i (math $i + 2)
            case '--config=*'
                set -l val (string replace -- '--config=' '' $cmd[$i])
                set cfg_args --config $val
                set i (math $i + 1)
            case '*'
                set i (math $i + 1)
        end
    end
    ghup $cfg_args __complete apps 2>/dev/null
end

`, strings.Join(allCmds, " "))

	b.WriteString("# Global flags\n")
	for _, f := range m.GlobalFlags {
		b.WriteString(fishFlagCompletion("", f))
		b.WriteByte('\n')
	}

	b.WriteString("\n# Subcommands\n")
	for _, cmd := range m.Commands {
		fmt.Fprintf(&b, "complete -c ghup -f -n '__ghup_needs_command' -a '%s' -d '%s'\n",
			cmd.Name, escapeFishSingleQuoted(cmd.Help))
		for _, alias := range cmd.Aliases {
			desc := fmt.Sprintf("Alias for %s", cmd.Name)
			if cmd.Help != "" {
				desc = fmt.Sprintf("%s (%s)", cmd.Help, desc)
			}
			fmt.Fprintf(&b, "complete -c ghup -f -n '__ghup_needs_command' -a '%s' -d '%s'\n",
				alias, escapeFishSingleQuoted(desc))
		}
	}

	b.WriteString("\n# Subcommand flags and arguments\n")
	for _, cmd := range m.Commands {
		cond := fmt.Sprintf("__ghup_using_command %s", strings.Join(cmd.allNames(), " "))
		for _, f := range cmd.Flags {
			b.WriteString(fishFlagCompletion(cond, f))
			b.WriteByte('\n')
		}
		if cmd.CompleteApps {
			fmt.Fprintf(&b, "complete -c ghup -f -n '%s' -a '(__ghup_apps)'\n", cond)
		} else if len(cmd.PositionalEnums) > 0 {
			fmt.Fprintf(&b, "complete -c ghup -f -n '%s' -a '%s'\n",
				cond, strings.Join(cmd.PositionalEnums, " "))
		}
	}

	return b.String()
}
