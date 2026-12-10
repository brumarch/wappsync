package wa

import (
	"fmt"
	"runtime/debug"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types/events"
)

// SessionLoss descreve por que esta máquina parou de capturar.
//
// Os dois campos vão parar no alerta publicado na nuvem, então são texto para
// pessoa: o motivo em uma linha e o que fazer para voltar a capturar.
type SessionLoss struct {
	Reason string
	Fix    string

	// At é quando o evento chegou, não quando o `run` reparou. Os dois podem
	// distar um ciclo inteiro se a queda cair no meio de uma publicação, e é
	// este horário que o alerta apresenta como início do buraco no histórico.
	At time.Time
}

// sessionLossFor traduz um evento do whatsmeow em interrupção da captura, ou
// devolve false se o evento não interrompe a captura.
//
// Vive fora do handler porque é a única parte desta lógica que dá para testar
// sem uma conta: entra um evento montado à mão, sai a descrição que o alerta
// publica. Ver "O que não é testável" no CLAUDE.md.
//
// now entra por parâmetro porque o ban temporário chega como duração ("expira
// em 2h") e o alerta é lido dias depois: só um horário absoluto serve.
func sessionLossFor(rawEvt any, now time.Time) (SessionLoss, bool) {
	loss, ok := classifyLoss(rawEvt, now)
	if ok {
		loss.At = now
	}
	return loss, ok
}

func classifyLoss(rawEvt any, now time.Time) (SessionLoss, bool) {
	switch evt := rawEvt.(type) {
	case *events.LoggedOut:
		// Reason só é preenchido quando o evento veio de uma recusa de
		// conexão; num stream:error ele fica zerado e imprimiria
		// "0: unknown error", que confunde mais do que informa.
		reason := "o WhatsApp desvinculou este aparelho"
		if evt.OnConnect {
			reason = fmt.Sprintf("o WhatsApp recusou a conexão e desvinculou este aparelho (%s)", evt.Reason)
		}
		return SessionLoss{
			Reason: reason,
			Fix:    "rode `wappsync login` nesta máquina para parear de novo",
		}, true

	case *events.StreamReplaced:
		return SessionLoss{
			Reason: "outra sessão assumiu este pareamento",
			Fix:    "nunca use o mesmo session.db em duas máquinas; cada uma precisa do seu próprio `wappsync login`",
		}, true

	case *events.ClientOutdated:
		// O pareamento continua válido — o que o servidor recusou foi a versão
		// do WhatsApp Web que o whatsmeow compilado anuncia. Mandar a pessoa
		// para o `login` aqui é mandar fazer a coisa errada: ele falha igual.
		return SessionLoss{
			Reason: fmt.Sprintf("o WhatsApp recusou a versão deste programa (%s) por estar desatualizada", Versions()),
			Fix:    outdatedFix,
		}, true

	case *events.TemporaryBan:
		reason := fmt.Sprintf("o WhatsApp suspendeu a conta temporariamente (código %s)", evt.Code)
		if evt.Expire > 0 {
			reason += fmt.Sprintf("; a suspensão expira em %s", now.Add(evt.Expire).Format(time.RFC3339))
		}
		return SessionLoss{
			Reason: reason,
			// Não reconectamos sozinhos quando o prazo vence: insistir contra
			// uma suspensão é o jeito mais curto de torná-la permanente.
			Fix: "aguarde a suspensão expirar e entenda o motivo antes de rodar `wappsync run` de novo; " +
				"`wappsync login` e reiniciar o processo não resolvem, e insistir pode agravar a suspensão",
		}, true
	}
	return SessionLoss{}, false
}

// outdatedFix é compartilhado entre o alerta do `run` e o erro do `login`: o
// sintoma aparece nos dois e o conserto é o mesmo.
const outdatedFix = "atualize o wappsync (`git pull` e recompile; se ainda falhar, o whatsmeow do go.mod " +
	"precisa de uma versão mais nova — ver \"O WhatsApp recusou a versão\" no README); " +
	"o pareamento continua válido e `wappsync login` não resolve"

// Versions descreve o que este binário anuncia ao WhatsApp: a versão do
// whatsmeow compilada e a do WhatsApp Web que ela declara. É o que diz, entre
// várias máquinas, qual ainda roda um binário que o servidor vai recusar.
func Versions() string {
	return fmt.Sprintf("whatsmeow %s, WhatsApp Web %s", whatsmeowModuleVersion(), store.GetWAVersion())
}

func whatsmeowModuleVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			if dep.Path == "go.mau.fi/whatsmeow" {
				return dep.Version
			}
		}
	}
	return "desconhecido"
}

// pairingFailure traduz o evento de falha do canal de QR em erro para pessoa.
// Existe por causa de um caso: "err-client-outdated" não dizia o que fazer, e
// quem o via tentava parear de novo — que falha do mesmo jeito.
func pairingFailure(event string) error {
	if event == whatsmeow.QRChannelClientOutdated.Event {
		return fmt.Errorf("o WhatsApp recusou a versão deste programa (%s) por estar desatualizada: %s", Versions(), outdatedFix)
	}
	return fmt.Errorf("pareamento falhou: %s", event)
}

// signalLoss avisa quem estiver esperando, sem nunca bloquear.
//
// Roda nas goroutines do whatsmeow, em paralelo com o ciclo de export: o canal
// é bufferizado em 1 e o envio é não-bloqueante de propósito. Se já houver um
// aviso na fila, o primeiro motivo é o que interessa — os eventos seguintes são
// consequência dele.
func (c *Client) signalLoss(loss SessionLoss) {
	if loss.At.IsZero() {
		loss.At = time.Now()
	}
	select {
	case c.lost <- loss:
	default:
	}
}

// SessionLost entrega o primeiro motivo pelo qual esta máquina deixou de
// capturar. Quem lê daqui deve tratar como terminal: nada volta a ser capturado
// sem intervenção.
func (c *Client) SessionLost() <-chan SessionLoss { return c.lost }
