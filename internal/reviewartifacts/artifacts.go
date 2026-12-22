package reviewartifacts

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hakastein/llamer/internal/artifacts"
	"github.com/hakastein/llamer/internal/domain"
	"github.com/hakastein/llamer/internal/harness"
	"github.com/hakastein/smith/redact"
)

type Run struct {
	*artifacts.Run
	journalDir, attemptsDir, briefsDir string
}

func Open(root string, startedAt time.Time) (*Run, error) {
	base, err := artifacts.Open(root, startedAt)
	if err != nil {
		return nil, err
	}
	r := &Run{
		Run:         base,
		journalDir:  filepath.Join(base.Path, "journal"),
		attemptsDir: filepath.Join(base.Path, "journal-attempts"),
		briefsDir:   filepath.Join(base.Path, "briefs"),
	}
	for _, dir := range []string{r.journalDir, r.briefsDir} {
		if err := os.MkdirAll(dir, 0o777); err != nil {
			return nil, err
		}
	}
	return r, nil
}

func (r *Run) OpenJournal(name string) *domain.Journal { return domain.OpenJournal(r.journalDir, name) }

// ArchiveJournal переносит журнал сорванной попытки этапа в journal-attempts,
// чтобы её события не попадали в свёртку прогона и оставались только в артефактах.
func (r *Run) ArchiveJournal(stageID string, attempt int) error {
	src := filepath.Join(r.journalDir, stageID+".jsonl")
	if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := os.MkdirAll(r.attemptsDir, 0o777); err != nil {
		return err
	}
	dst := filepath.Join(r.attemptsDir, fmt.Sprintf("%s-%d.jsonl", stageID, attempt))
	return os.Rename(src, dst)
}

func (r *Run) SaveBrief(stageKey string, brief *harness.Brief) (string, error) {
	data, err := json.MarshalIndent(brief, "", "  ")
	if err != nil {
		return "", err
	}
	path := filepath.Join(r.briefsDir, stageKey+".json")
	return path, os.WriteFile(path, append(data, '\n'), 0o666)
}

// RedactJournals — журналы пишет харнесс в окружении этапа, где секретов
// llamer нет, — и вымарать их там нечем. Вымарываются после прогона; сбой —
// ошибка прогона: невымаранный журнал иначе молча остался бы в артефактах.
func (r *Run) RedactJournals() error {
	if err := redactJournalDir(r.journalDir); err != nil {
		return err
	}
	if _, err := os.Stat(r.attemptsDir); err == nil {
		return redactJournalDir(r.attemptsDir)
	}
	return nil
}

func redactJournalDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if redacted := redact.Secrets(string(data)); redacted != string(data) {
			if err := os.WriteFile(path, []byte(redacted), 0o666); err != nil {
				return err
			}
		}
	}
	return nil
}
