package remote

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// todosOsBytes é o corpo que um anexo exige que sobreviva: NUL, CR, LF, bytes
// altos e nenhuma quebra de linha no fim.
func todosOsBytes() []byte {
	b := make([]byte, 0, 512)
	for i := 0; i < 256; i++ {
		b = append(b, byte(i))
	}
	return append(b, []byte("\r\n\x00fim sem quebra de linha")...)
}

func TestFolderPutGetIdaEVolta(t *testing.T) {
	be, _ := folderBackend(t)
	ctx := context.Background()
	corpo := todosOsBytes()

	// O diretório intermediário não existe: Put precisa criá-lo.
	if err := be.Put(ctx, "media/casa/abc.bin", corpo); err != nil {
		t.Fatal(err)
	}
	got, err := be.Get(ctx, "media/casa/abc.bin")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, corpo) {
		t.Errorf("bytes mudaram na ida e volta: %d lidos, %d gravados", len(got), len(corpo))
	}
}

// A escrita é por temporário + rename, e no caminho de sucesso não pode sobrar
// nada além do arquivo final: o cliente de sincronização subiria a sobra. O
// caminho de FALHA (a limpeza do temporário) não está coberto aqui — provocar
// um rename que falha de forma portável custa mais do que o teste vale.
func TestFolderPutNaoDeixaTemporario(t *testing.T) {
	be, root := folderBackend(t)
	ctx := context.Background()

	if err := be.Put(ctx, "shards/casa.jsonl", []byte("um")); err != nil {
		t.Fatal(err)
	}
	// Sobrescrever é o caso comum (todo ciclo regrava o próprio shard), e é
	// onde o Windows exige o caminho de remover antes de renomear.
	if err := be.Put(ctx, "shards/casa.jsonl", []byte("dois")); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(filepath.Join(root, "shards"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "casa.jsonl" {
		var nomes []string
		for _, e := range entries {
			nomes = append(nomes, e.Name())
		}
		t.Errorf("sobrou algo além do arquivo final: %v", nomes)
	}
	got, _ := be.Get(ctx, "shards/casa.jsonl")
	if string(got) != "dois" {
		t.Errorf("conteúdo = %q, queria a segunda escrita", got)
	}
}

// O merge distingue "ainda não existe" de "não consegui ler": o primeiro é o
// estado normal de uma máquina nova, o segundo aborta a publicação.
func TestFolderGetInexistenteDevolveErrNotExist(t *testing.T) {
	be, _ := folderBackend(t)
	if _, err := be.Get(context.Background(), "shards/ninguem.jsonl"); !errors.Is(err, ErrNotExist) {
		t.Errorf("err = %v, queria ErrNotExist", err)
	}
}

func TestFolderListIgnoraTemporarioEDiretorio(t *testing.T) {
	be, root := folderBackend(t)
	ctx := context.Background()

	for _, nome := range []string{"b.jsonl", "a.jsonl"} {
		if err := be.Put(ctx, "shards/"+nome, []byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	// Um Put de OUTRA máquina pego no meio: o temporário existe na pasta
	// sincronizada, e listá-lo como shard faria o merge tentar lê-lo.
	if err := os.WriteFile(filepath.Join(root, "shards", ".tmp-123"), []byte("parcial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "shards", "subpasta"), 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := be.List(ctx, "shards")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a.jsonl", "b.jsonl"}; !reflect.DeepEqual(got, want) {
		t.Errorf("List = %v, queria %v (ordenado, sem temporário nem diretório)", got, want)
	}
}

func TestFolderListDeDiretorioInexistenteEVazia(t *testing.T) {
	be, _ := folderBackend(t)
	got, err := be.List(context.Background(), "nunca-criado")
	if err != nil || len(got) != 0 {
		t.Errorf("List = %v, %v; queria vazio sem erro", got, err)
	}
}

func TestNewBackendDesconhecidoENone(t *testing.T) {
	cfg := configCom("none")
	if be, err := New(cfg); be != nil || err != nil {
		t.Errorf("backend none = %v, %v; queria nil, nil", be, err)
	}
	cfg = configCom("ftp")
	if _, err := New(cfg); err == nil || !strings.Contains(err.Error(), "ftp") {
		t.Errorf("backend desconhecido não foi recusado pelo nome: %v", err)
	}
}
