# Audit BlazeAI (Opus)

Data: 2026-12-21. Făcut fără `audit.md`, fără `coder` sau subagenți. Nicio modificare de cod.

## Verificări automate

Toate trec: `gofmt`, `go vet`, `staticcheck`, `govulncheck` (nicio vulnerabilitate), `go test -race ./...`.

## Acoperire manuală

Citite: bucla de turn și joburile de fundal din runtime, delegarea către workeri, tool-urile shell / write_file / replace_block / web_fetch, limitarea output-ului, sesiunile, compactarea, parserele de stream (OpenAI Chat, Responses, Anthropic), auto-update-ul, scheduler-ul de daemons, bucla Telegram.

Necitite integral: consola (`internal/console/console.go`, 3.500 de linii), `internal/config/config.go`, `internal/prompt/prompt.go`.

## Probleme găsite

### Medii

**1. Un răspuns tăiat de limita de tokeni e tratat ca răspuns complet (OpenAI Chat și Anthropic).**
Verificarea din `internal/runtime/runtime.go:547` caută motivul opririi (`length` / `content_filter`), dar doar parserul Google completează câmpul `FinishReason`.
- `parseSSEStream` (`internal/provider/provider.go:951`) ignoră `choice.finish_reason`.
- Parserul Anthropic nu citește `stop_reason` din `message_delta` (`internal/provider/anthropic_stream.go:375`).
- Efect: la `max_tokens`, `length` sau `refusal`, textul trunchiat e salvat ca răspuns final și turul se încheie fără nicio eroare. Contrazice regula „fără eșecuri silențioase”. **DONE.**

**2. Responses API: `response.incomplete` nu e tratat** (`internal/provider/openai_responses.go:622`).
Stream-ul ajunge la EOF și apare eroarea înșelătoare „provider stream ended before completion”. Motivul real (`max_output_tokens`) se pierde, iar textul parțial nu e salvat. **DONE.**

**3. Compactarea nu poate rula fără o măsurătoare anterioară de tokeni** (`internal/runtime/runtime.go:389`, `:831`).
Compactarea pornește doar dacă există `baseline`, adică usage-ul raportat de un apel anterior reușit. Acesta lipsește după resume, după schimbarea modelului (`applyModel` îl șterge) și după repornirea procesului.
- Dacă sesiunea depășește deja fereastra modelului (de exemplu după trecerea pe un model cu context mai mic), primul apel eșuează, deci nu apare niciodată `baseline`.
- Nici tool-ul `compact` nu ajută: setează doar `compactionRequested`, care e verificat tot sub condiția `hasEstimate`.
- Rezultat: sesiunea rămâne blocată fără cale de recuperare. **DONE.**

**4. Timeout-ul unui daemon lasă procese orfane** (`internal/daemons/scheduler.go:297`, `:367`).
Scheduler-ul trimite SIGKILL pe grupul de procese al `-daemon`. Tool-ul shell pornește fiecare comandă cu `Setsid` (`internal/tools/shell_process_linux.go:23`), deci în altă sesiune și alt grup. SIGKILL nu lasă procesului `-daemon` timp să-și oprească shell-urile, așa că comenzile lungi continuă să ruleze după „timeout”. Contrazice „process-group timeout kills” din CLAUDE.md.

### Mici **DONE.**

**5. `web_fetch` aruncă tot ce e în `<form>` și `<header>`** (`internal/tools/web_fetch.go:149`).
Paginile (de exemplu ASP.NET WebForms) care învelesc tot conținutul într-un `<form>` ies goale. Titlul articolului dintr-un `<header>` din `<article>` se pierde. Textul nu e convertit din alt charset decât UTF-8. **DONE.**

**6. Limita de mărime a sesiunii e aplicată doar la citire** (`internal/session/session.go`).
`Load` refuză fișiere peste 100 MB, dar `save` scrie orice mărime. O sesiune foarte mare se salvează, dar apoi nu mai poate fi redeschisă. **DONE.**

**7. Telegram: joburile terminate pornesc turul cu până la 30s întârziere** (`internal/telegram/telegram.go:226`).
`WakePending` e verificat doar după ce se întoarce long-poll-ul de 30s; `JobEvents()` nu e folosit aici. **DONE.**

**8. Permisiuni pe fișierele sesiunii Telegram** (`internal/telegram/telegram.go:113`).
Folderul sesiunii e creat cu 0755. Rapoartele workerilor, task-urile și notițele sunt scrise cu 0644 (`internal/runtime/agent_orchestration.go`, `internal/tools/append_note_tool.go`). La sesiunile din consolă folderul părinte e 0700, deci acolo nu contează; la Telegram, ceilalți utilizatori locali le pot citi. **DONE.**

**9. Costuri de performanță** (observații, nemăsurate):
- Responses concatenează textul cu `+=` (`internal/provider/openai_responses.go:566`), cost O(n²); Chat folosește corect `strings.Builder`.
- `Session.Append` rescrie tot `session.json` la fiecare mesaj, cost O(n²) pe sesiuni lungi.

## Zone verificate fără probleme

- **Shell:** parola sudo e trimisă doar pe fd 3 la validare; `Setsid` elimină terminalul de control, deci un sudo neaprobat nu poate refolosi credențialele din cache. Valoarea `BLAZEAI_SECRET` e ștearsă din rezultate înainte de salvare. Output-ul are plafon și procesul e oprit la depășire.
- **Auto-update:** fișierul de checksum-uri e semnat ed25519 și conține numele asset-ului cu versiunea, ceea ce previne retrogradarea. Redirecționările sunt permise doar spre GitHub. Binarul e verificat ca ELF și pornit de probă, cu revenire la backup dacă eșuează.
- **Fișiere:** `replace_block` detectează modificările concurente; tool-urile de scriere refuză symlink-uri.
- **Nume:** numele de worker / skill / child-id sunt validate împotriva path traversal.
- **Joburi de fundal:** notificările sunt șterse doar după ce au fost salvate; `KillJob` și `StopJobs` sunt apelate la fiecare schimbare de sesiune.
- **Config:** configurația și bridge-ul Telegram sunt scrise cu 0600.

## Recomandare

Prioritate: 1–4.
