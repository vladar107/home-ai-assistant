package locale

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The assistant's grammatical gender is a deployment setting that only the model's replies follow,
// so a fixed Russian text must not speak of the assistant in a gendered form: no first-person past
// tense ("я проверил") and no gendered short form ("я готов", "сам я"). The check reads the word
// after "я" and its particles, and a past form that opens a sentence without a subject ("Проверил
// почту"), so a past form later in a sentence without the pronoun escapes it.
var gendered = regexp.MustCompile(`(?i)(^|[^\p{L}])я(\s+(не|уже|всё|все|тоже|также|же|бы|сейчас|только|сам|сама))*\s+(\p{L}+(л|ла|лся|лась)|\p{L}*мог|рад|рада|готов|готова|уверен|уверена|должен|должна|согласен|согласна|вынужден|вынуждена|обязан|обязана|занят|занята)([^\p{L}]|$)|(^|[^\p{L}])(сам|сама)\s+я([^\p{L}]|$)|(^|[.!?;]\s+)(не\s+)?(?P<opener>\p{L}+(л|ла|лся|лась))\s+\p{L}`)

// notPast lists words that open a sentence and end like a past form but are not one.
var notPast = map[string]bool{"сначала": true, "файл": true}

func TestFixedRussianTextsKeepTheAssistantUngendered(t *testing.T) {
	for _, text := range []string{"Я проверил календарь.", "я уже отправила письмо", "Сам я отвечаю только тебе.", "Я готова.", "чтобы я мог читать", "Я был готов.", "я не стал отвечать", "Я вынужден отказать.", "Проверил незакрытые дела; всё выше.", "Готово. Нашла два письма."} {
		if findGendered(text) == "" {
			t.Errorf("%q passed the check", text)
		}
	}
	for _, text := range []string{"Я слежу за ценой.", "Я могу напомнить завтра.", "Ответ не ушёл.", "Я пока слушать не умею.", "Я пришлю файл завтра.", "Я покажу канал.", "Сначала укажи адрес.", "Файл слишком большой.", "я могу предложить сохранить, как он был выполнен"} {
		if found := findGendered(text); found != "" {
			t.Errorf("%q was flagged at %q", text, found)
		}
	}

	root := moduleRoot(t)
	fset := token.NewFileSet()
	walk := func(file string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules" || name == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		parsed, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			return err
		}
		alias := localeName(parsed, func(token.Pos, string, ...any) {})
		ast.Inspect(parsed, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			var russian []ast.Expr
			switch isLocaleCall(call, alias, parsed.Name.Name) {
			case "T":
				russian = call.Args[1:]
			case "N":
				russian = call.Args[2:]
			}
			for _, arg := range russian {
				text, ok := constantString(arg)
				if !ok {
					continue
				}
				if found := findGendered(text); found != "" {
					t.Errorf("%s: a fixed Russian text speaks of the assistant in a gendered form: %q", fset.Position(arg.Pos()), found)
				}
			}
			return true
		})
		return nil
	}
	for _, dir := range []string{"cmd", "internal"} {
		if err := filepath.WalkDir(filepath.Join(root, dir), walk); err != nil {
			t.Fatal(err)
		}
	}
}

func findGendered(text string) string {
	opener := gendered.SubexpIndex("opener")
	for _, match := range gendered.FindAllStringSubmatch(text, -1) {
		if !notPast[strings.ToLower(match[opener])] {
			return strings.TrimSpace(match[0])
		}
	}
	return ""
}
