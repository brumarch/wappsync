package remote

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/brumarch/wappsync/internal/config"
)

func configCom(backend string) *config.Config {
	return &config.Config{Remote: config.Remote{Backend: backend}}
}

// fakeRclone põe no PATH um rclone falso que guarda os "objetos" numa pasta
// local e registra cada invocação, um argumento por linha. Devolve o backend
// criado por New (para exercitar também a montagem da raiz) e o diretório de
// trabalho do falso.
//
// Cobre o que é nosso — a linha de comando montada, o que vai no stdin e o
// parse de stdout/stderr — sem fingir que cobre o rclone de verdade. As
// mensagens de erro imitam as do rclone real porque é por elas que `run`
// reconhece "não existe".
func fakeRclone(t *testing.T) (Backend, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("o binário falso é um script de shell")
	}

	dir := t.TempDir()
	store := filepath.Join(dir, "store")
	script := `#!/bin/sh
for a in "$@"; do printf '%s\n' "$a" >> "` + dir + `/args"; done
printf -- '--\n' >> "` + dir + `/args"
cmd="$1"; shift
for a in "$@"; do last="$a"; done
obj="` + store + `/$(printf '%s' "$last" | tr ':' '/')"
case "$cmd" in
  rcat) mkdir -p "$(dirname "$obj")" && cat > "$obj" ;;
  cat)
    if [ ! -f "$obj" ]; then echo "Failed to cat: object not found" >&2; exit 4; fi
    cat "$obj" ;;
  lsf)
    if [ ! -d "$obj" ]; then echo "Failed to lsf: directory not found" >&2; exit 3; fi
    # Em ordem inversa de propósito: o rclone real não promete ordem, e o
    # glob do shell devolveria tudo já ordenado, escondendo a falta do sort.
    ls -r "$obj" | while read -r f; do [ -f "$obj/$f" ] && echo "$f"; done; exit 0 ;;
  deletefile)
    if [ ! -f "$obj" ]; then echo "Failed to deletefile: object not found" >&2; exit 4; fi
    rm "$obj" ;;
  *) echo "comando inesperado: $cmd" >&2; exit 64 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "rclone"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cfg := configCom("rclone")
	cfg.Remote.Prefix = "wapp"
	// A barra final é o que a pessoa digita ao copiar do `rclone listremotes`;
	// sem o TrimSuffix o caminho sairia com "//".
	cfg.Remote.Rclone = config.RcloneRemote{Binary: "rclone", Remote: "gdrive:base/"}
	be, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return be, dir
}

// invocacoes devolve as linhas de comando que o rclone falso recebeu.
func invocacoes(t *testing.T, dir string) [][]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	var atual []string
	for _, linha := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if linha == "--" {
			out = append(out, atual)
			atual = nil
			continue
		}
		atual = append(atual, linha)
	}
	return out
}

// rcat com corpo binário é caminho quente desde os anexos: o corpo vai por
// stdin e precisa chegar byte a byte, e voltar igual pelo stdout do `cat`.
func TestRclonePutGetEntregaBytesIntactos(t *testing.T) {
	be, dir := fakeRclone(t)
	ctx := context.Background()
	corpo := todosOsBytes()

	if err := be.Put(ctx, "media/casa/abc.bin", corpo); err != nil {
		t.Fatal(err)
	}
	noDisco, err := os.ReadFile(filepath.Join(dir, "store", "gdrive", "base", "wapp", "media", "casa", "abc.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(noDisco, corpo) {
		t.Errorf("rcat recebeu %d bytes diferentes dos %d enviados", len(noDisco), len(corpo))
	}

	got, err := be.Get(ctx, "media/casa/abc.bin")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, corpo) {
		t.Errorf("cat devolveu %d bytes diferentes dos %d gravados", len(got), len(corpo))
	}

	want := [][]string{
		{"rcat", "gdrive:base/wapp/media/casa/abc.bin"},
		{"cat", "gdrive:base/wapp/media/casa/abc.bin"},
	}
	if inv := invocacoes(t, dir); !reflect.DeepEqual(inv, want) {
		t.Errorf("linhas de comando = %v\nqueria          %v", inv, want)
	}
}

// Corpo vazio ainda é corpo: o arquivo precisa existir depois do Put. Não é
// trava da distinção nil/vazio em `run` — com stdin nil o processo herda
// /dev/null e o resultado é o mesmo; a mutação confirma que passa nos dois.
func TestRclonePutDeCorpoVazioCriaOArquivo(t *testing.T) {
	be, _ := fakeRclone(t)
	ctx := context.Background()
	if err := be.Put(ctx, "latest/vazio.txt", []byte{}); err != nil {
		t.Fatal(err)
	}
	got, err := be.Get(ctx, "latest/vazio.txt")
	if err != nil || len(got) != 0 {
		t.Errorf("Get = %q, %v; queria vazio sem erro", got, err)
	}
}

// As três ausências têm contratos diferentes, e o merge depende de cada um:
// Get devolve ErrNotExist, List devolve vazio, Delete não reclama.
func TestRcloneAusenciaTemTresContratos(t *testing.T) {
	be, _ := fakeRclone(t)
	ctx := context.Background()

	if _, err := be.Get(ctx, "shards/ninguem.jsonl"); !errors.Is(err, ErrNotExist) {
		t.Errorf("Get de inexistente: err = %v, queria ErrNotExist", err)
	}
	if got, err := be.List(ctx, "shards"); err != nil || len(got) != 0 {
		t.Errorf("List de diretório inexistente = %v, %v; queria vazio sem erro", got, err)
	}
	if err := be.Delete(ctx, "media/casa/sumiu.bin"); err != nil {
		t.Errorf("Delete de inexistente: err = %v, queria nil", err)
	}
}

func TestRcloneListPedeSoArquivosEOrdena(t *testing.T) {
	be, dir := fakeRclone(t)
	ctx := context.Background()

	for _, nome := range []string{"b.jsonl", "a.jsonl"} {
		if err := be.Put(ctx, "shards/"+nome, []byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	got, err := be.List(ctx, "shards")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a.jsonl", "b.jsonl"}; !reflect.DeepEqual(got, want) {
		t.Errorf("List = %v, queria %v", got, want)
	}

	inv := invocacoes(t, dir)
	// Sem --files-only o lsf devolve subdiretórios ("casa/"), e o merge
	// tentaria ler um diretório como shard.
	if want := []string{"lsf", "--files-only", "gdrive:base/wapp/shards"}; !reflect.DeepEqual(inv[len(inv)-1], want) {
		t.Errorf("linha de comando do List = %v, queria %v", inv[len(inv)-1], want)
	}
}

func TestRcloneDeleteChamaDeletefileNoCaminhoCerto(t *testing.T) {
	be, dir := fakeRclone(t)
	ctx := context.Background()

	if err := be.Put(ctx, "media/casa/abc.bin", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := be.Delete(ctx, "media/casa/abc.bin"); err != nil {
		t.Fatal(err)
	}
	if _, err := be.Get(ctx, "media/casa/abc.bin"); !errors.Is(err, ErrNotExist) {
		t.Errorf("o arquivo continua lá depois do Delete: err = %v", err)
	}
	inv := invocacoes(t, dir)
	if want := []string{"deletefile", "gdrive:base/wapp/media/casa/abc.bin"}; !reflect.DeepEqual(inv[1], want) {
		t.Errorf("linha de comando do Delete = %v, queria %v", inv[1], want)
	}
}

// Falha que não é ausência não pode virar ErrNotExist: o merge trataria um
// shard ilegível (cota estourada, token vencido) como máquina nova e
// publicaria um consolidado sem ele.
func TestRcloneOutraFalhaNaoViraErrNotExist(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("o binário falso é um script de shell")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "rclone")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'couldn’t fetch token: invalid_grant' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := &rclone{bin: bin, root: "gdrive:wapp"}

	_, err := r.Get(context.Background(), "shards/casa.jsonl")
	if err == nil || errors.Is(err, ErrNotExist) {
		t.Fatalf("err = %v, queria uma falha que NÃO seja ErrNotExist", err)
	}
	if !strings.Contains(err.Error(), "invalid_grant") {
		t.Errorf("o erro não carrega o stderr do rclone: %v", err)
	}
	if _, err := r.List(context.Background(), "shards"); err == nil {
		t.Error("List engoliu uma falha que não é ausência")
	}
}

func TestNewRcloneForaDoPathFalhaNaConstrucao(t *testing.T) {
	cfg := configCom("rclone")
	cfg.Remote.Rclone = config.RcloneRemote{Binary: "rclone-que-nao-existe-xyz", Remote: "gdrive:"}
	if _, err := New(cfg); err == nil || !strings.Contains(err.Error(), "rclone-que-nao-existe-xyz") {
		t.Errorf("err = %v, queria recusa citando o binário", err)
	}
}

// exec.CommandContext mata o filho, mas um neto que herdou o stdout segura o
// Wait até ELE terminar — sem WaitDelay, um rclone travado prende o ciclo de
// publicação pelo tempo do neto, não pelo do contexto.
func TestRcloneCanceladoNaoEsperaONeto(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("o binário falso é um script de shell")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "rclone")
	// O neto (sleep em background) herda o stdout; o filho também dorme.
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nsleep 20 &\nsleep 20\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := &rclone{bin: bin, root: "gdrive:wapp"}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	inicio := time.Now()
	_, err := r.Get(ctx, "shards/casa.jsonl")
	if err == nil {
		t.Fatal("um rclone que não termina devolveu sucesso")
	}
	if levou := time.Since(inicio); levou > 5*time.Second {
		t.Errorf("Get levou %s depois de um contexto de 200ms: ficou preso no neto", levou.Round(time.Millisecond))
	}
}
