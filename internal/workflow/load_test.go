package workflow_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hakastein/llamer/internal/harness"
	"github.com/hakastein/llamer/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type files map[string]string

const sdk = `const { Stage, Command, Data, file, skill, choice, integer, text } = require("llamer"); `

func scriptDir(t *testing.T, sources files) string {
	t.Helper()
	dir := t.TempDir()
	for name, source := range sources {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(source), 0o600))
	}
	return dir
}

func load(t *testing.T, sources files) *workflow.Workflow {
	t.Helper()
	w, err := workflow.Load(t.Context(), scriptDir(t, sources))
	require.NoError(t, err)
	require.NotNil(t, w)
	return w
}

func TestStageDeclaration(t *testing.T) {
	t.Parallel()
	w := load(t, files{
		"logic.md": "Проверь логику.",
		"review.js": sdk + `
const verdict = new Command("assess", "record the verdict")
  .addOption("risk", choice("low", "high"), "how risky")
  .addOption("level", integer(1, 5), "how deep")
  .addOption("risk-reason", text(), "why");
new Data("issue", "The issue");
new Stage("bare");
new Stage("logic")
  .addInstruction("Отвечай по-русски.")
  .addInstruction(file("logic.md"))
  .addInstruction(skill("reviewing"))
  .addSkill("backend")
  .allow("rg", "review finding")
  .requireCommand(verdict)
  .requireCommand("review summary")
  .useProjectInstructions()
  .setDriver("pool")
  .setLevel(2)
  .setTimeout("40m")
  .setOptional();
exports.review = async () => {};
`,
	})

	readOnly := []string{"diff", "list", "blame", "thread", "stop"}
	require.Len(t, w.Stages, 2)
	bare := w.Stages[0]
	assert.Equal(t, "bare", bare.Name)
	assert.Empty(t, bare.Driver)
	assert.Zero(t, bare.Level)
	assert.Equal(t, 20*time.Minute, bare.Timeout)
	assert.False(t, bare.Optional)
	assert.False(t, bare.ProjectInstructions)
	assert.ElementsMatch(t, readOnly, bare.Commands)

	logic := w.Stages[1]
	assert.Equal(t, "logic", logic.Name)
	assert.Equal(t, "pool", logic.Driver)
	assert.Equal(t, 2, logic.Level)
	assert.Equal(t, 40*time.Minute, logic.Timeout)
	assert.True(t, logic.Optional)
	assert.True(t, logic.ProjectInstructions)
	assert.Equal(t, []workflow.Instruction{{Text: "Отвечай по-русски."}, {Text: "Проверь логику."}, {Skill: "reviewing"}}, logic.Instructions)
	assert.Equal(t, []string{"backend"}, logic.Skills)
	assert.Equal(t, []string{"rg"}, logic.Allow)
	assert.ElementsMatch(t, append(readOnly, "finding", "assess", "summary"), logic.Commands)
	assert.Equal(t, []string{"assess", "summary"}, logic.Required)
	assert.Equal(t, []harness.DeclaredCommand{{
		Name: "assess", Description: "record the verdict",
		Options: []harness.DeclaredOption{
			{Name: "risk", Type: "choice", Choices: []string{"low", "high"}, Hint: "how risky"},
			{Name: "level", Type: "integer", Min: 1, Max: 5, Hint: "how deep"},
			{Name: "risk-reason", Type: "text", Hint: "why"},
		},
	}}, logic.Declared)

	assert.Equal(t, []workflow.Datum{{Name: "issue", Description: "The issue"}}, w.Data)
}

func TestScriptErrorNamesFileAndLine(t *testing.T) {
	t.Parallel()
	for name, statement := range map[string]string{
		"syntax":                    `new Stage("logic";`,
		"exception":                 `undefined.stage;`,
		"stage name":                `new Stage("Logic");`,
		"same stage twice":          `new Stage("logic"); new Stage("logic");`,
		"same data twice":           `new Data("issue", "a"); new Data("issue", "b");`,
		"option name":               `new Command("assess", "a").addOption("Risk", text(), "b");`,
		"unknown review command":    `new Stage("logic").allow("review fnding");`,
		"shell metacharacters":      `new Stage("logic").allow("rg | sh");`,
		"skill in prompt and offer": `new Stage("logic").addInstruction(skill("a")).addSkill("a");`,
		"level":                     `new Stage("logic").setLevel(0);`,
		"timeout":                   `new Stage("logic").setTimeout("долго");`,
		"missing prompt file":       `new Stage("logic").addInstruction(file("absent.md"));`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := workflow.Load(t.Context(), scriptDir(t, files{"review.js": sdk + "\n\n" + statement + "\nexports.review = async () => {};\n"}))
			assert.ErrorContains(t, err, "review.js:3")
		})
	}
}

func TestScriptRequiresOnlyItsDirectory(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		module string
		loads  bool
	}{
		"own module":        {"./lib/own", true},
		"parent directory":  {"../outside", false},
		"link to a file":    {"./linked", false},
		"link to directory": {"./linked-dir/outside", false},
		"Node module":       {"fs", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			outside := scriptDir(t, files{"outside.js": `exports.name = "logic";`})
			dir := filepath.Join(outside, "workflows")
			require.NoError(t, os.CopyFS(dir, os.DirFS(scriptDir(t, files{
				"lib/own.js": `exports.name = "logic";`,
				"review.js":  sdk + `new Stage(require("` + c.module + `").name); exports.review = async () => {};`,
			}))))
			require.NoError(t, os.Symlink(filepath.Join(outside, "outside.js"), filepath.Join(dir, "linked.js")))
			require.NoError(t, os.Symlink(outside, filepath.Join(dir, "linked-dir")))

			w, err := workflow.Load(t.Context(), dir)
			if !c.loads {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, w)
			assert.Len(t, w.Stages, 1)
		})
	}
}

func TestMissingScriptNamesFullPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_, err := workflow.Load(t.Context(), dir)
	assert.ErrorContains(t, err, filepath.Join(dir, "review.js"))
}

func TestLoadTimeIsLimited(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	_, err := workflow.Load(ctx, scriptDir(t, files{"review.js": `while (true) {}`}))
	require.Error(t, err)
	assert.NoError(t, ctx.Err())
}
