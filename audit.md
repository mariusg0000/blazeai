# Audit BlazeAI — raport read-only (runda 2)

- Data: 2026-12-21
- Repo: `/mnt/DATA/Work/AI/PROJECTS/BlazeAI`, HEAD `19c5f3a`
- Scope: întregul repo, 5 audituri paralele pe module. Dimensiuni: corectitudine, securitate, concurență, erori/fallback-uri interzise, leak-uri/citiri nelimitate, goluri de testare, conflicte cod/spec `[X]` (semnalate, nereconciliate). Finding-urile reparate din runda 1 nu sunt re-raportate.
- Total: **0 CRITICAL, 3 HIGH, 20 MEDIUM, 43 LOW**.
- Cele 3 HIGH reverificate manual în sursă la consolidare.
- Verificări CI (`.github/workflows/ci.yml`): toate PASS (gofmt, vet, `go test -race`, staticcheck v0.8.2, govulncheck v1.11.0, build linux/arm64) — detalii în secțiunea 5.

## Sumar HIGH

1. **Shell: `<-done` după kill blochează tura la infinit** dacă un descendent `setsid` ține pipe-urile deschise — `internal/tools/shell.go:214-233` (fără `cmd.WaitDelay`). Detalii: secțiunea 3, #1.
2. **Watcher-ul ESC citește stdin în timpul promptului sudo** — taste pierdute; ESC anulează întreaga tură — `internal/console/console.go:3009`, `internal/console/turn_input_unix.go:70-96`, fără mecanism de pauză. Detalii: secțiunea 4, #1.
3. **Telegram: mesaje peste 4096 caractere (activitate/notificări/erori) → send eșuat → fatal, bridge-ul iese** — `internal/telegram/handler.go:591-596`, `internal/telegram/telegram.go:359-381`. Detalii: secțiunea 4, #2.

## 1. Audit BlazeAI — runtime și provider (read-only)


- Data: 2026-12-21
- Repo: `/mnt/DATA/Work/AI/PROJECTS/BlazeAI`, HEAD `19c5f3a` (branch main)
- Scop: `internal/runtime/` și `internal/provider/` (fișiere non-test), citite integral; teste doar prin nume de funcții
- Mod: read-only. Nu s-au modificat fișiere din repo, nu s-au făcut scrieri Git, nu s-au rulat build-uri sau teste
- Total: **0 CRITICAL, 0 HIGH, 4 MEDIUM, 9 LOW**

### Remedieri anterioare

- Incomplete sau parțial rezolvate, raportate din nou:
  - F2 (fix pentru „motive de finish Google”, audit MEDIUM 3): maparea există, dar runtime nu o consumă.
  - F3 (fix pentru „`*config.Config` partajat”, audit MEDIUM 8): snapshot-ul copilului copiază structura, nu slice-ul `Providers`.
  - F1 (fix pentru „secret/parolă sudo în job-uri”, audit HIGH 13): codul șterge valorile, specul spune să le păstreze.
- Restul remedierilor din auditul anterior, verificate în sursă pentru acest scop, sunt rezolvate și nu sunt raportate.

### Constatări, ordonate de la cea mai gravă

#### MEDIUM

**F1. Joburile background pierd parola sudo și BLAZEAI_SECRET aprobate; codul contrazice specul [X]**

- Loc: `internal/runtime/jobs.go:202-204` (comentariu HOW), `internal/runtime/jobs.go:254` (`tools.WithoutSecrets`), `internal/tools/shell.go:459-470`, `internal/tools/shell.go:173`, `internal/tools/shell.go:202`; spec `specs/runtime/background-jobs.md:13`.
- Defect: `runtime.go:597-630` cere aprobarea sudo și parola și `runtime.go:629` le pune în `toolCtx`. Ramura background (`runtime.go:696-697`) primește acel context, dar `startBackgroundCall` construiește `jobCtx` cu `WithoutSecrets`, care întoarce `nil` pentru cheile `sudoPasswordKey` și `secretKey`. Specul [X] spune contrariul: „the job's context keeps the turn's values (sudo password, secret)”.
- Scenariu: utilizatorul aprobă sudo și introduce parola pentru un `shell` cu `background=true`. Jobul rulează cu `sudoPass == ""` (`shell.go:173`), deci nu se creează pipe-ul, iar sudo eșuează. Pentru `BLAZEAI_SECRET`, `secretFrom` întoarce gol (`shell.go:202`) și variabila lipsește din mediu. Parola introdusă nu ajunge niciunde și nu apare nicio eroare care să explice asta.
- Recomandare: decizie pentru Main, nereconciliată aici. Fie codul revine la specul [X] (atunci riscul de păstrare a parolei pe durata jobului, raportat la audit HIGH 13, revine), fie specul se corectează și background-ul refuză `sudo` și secretul înainte de prompt, cu eroare explicită. **DONE.**

**F2. Motivul de finish Google nu ajunge la runtime; fix anterior incomplet**

- Loc: `internal/provider/google_stream.go:350-357` și `:358-360`; `internal/runtime/runtime.go:457-463` (nu citește `FinishReason`). Căutare în `internal/`: `Response.FinishReason` nu are niciun consumator în afara pachetului `provider`.
- Defect: `googleFinishReason` mapează `SAFETY` și alte motive la `content_filter` și `MAX_TOKENS` la `length`, dar `parseGoogleSSE` returnează `(result, nil)`. Niciun apelant nu verifică câmpul.
- Scenariu: răspuns trunchiat la `MAX_TOKENS` sau blocat la `SAFETY` fără text. `runTurnLoop` vede `len(resp.ToolCalls) == 0`, întoarce `nil` (`runtime.go:543-545`) și nu persistă nimic (`shouldPersistAssistantMessage` e fals). Utilizatorul nu primește niciun mesaj. Testele `TestGoogleStopFinishReason` și `TestGoogleSafetyCandidateFinishReason` verifică doar maparea din provider, nu comportamentul din runtime.
- Recomandare: runtime sau provider trebuie să trateze `content_filter` și `length` fără tool calls ca eroare explicită (tipată), și să existe un test la nivel de runtime. **DONE.**

**F3. Snapshot-ul de config al copilului partajează slice-ul `Providers`; refresh-ul OAuth din job scrie în config partajat concurent**

- Loc: `internal/runtime/agent_orchestration.go:111-112` și `:122` (`cfgCopy := *a.Config`, `cfg: &cfgCopy`); `internal/provider/provider.go:295-302` (`OAuthStore`: `current.OAuth = &updated`, apoi `cfg.Save()`); `internal/config/config.go:1200-1203` (`ProviderByName` întoarce pointer în slice-ul comun).
- Defect: copia structurii nu copiază slice-ul `Providers`, deci copilul și părintele au același backing array. Comentariul de la `agent_orchestration.go:109` spune că un copil care rulează nu poate fi afectat, ceea ce nu e adevărat pentru `Providers`. Contractul din `CLAUDE.md` cere ca apelanții să serializeze accesul la `Config`; joburile background rulează pe alte goroutine-uri.
- Scenariu: un worker background pe un cont ChatGPT OAuth reîmprospătează token-ul, în timp ce turul principal reîmprospătează același cont. Au loc două scrieri concurente în `Providers[i].OAuth` (data race, vizibil cu `-race`) și două `Save` concurente pe `config.json`. Refresh token-urile se rotesc, deci ultima scriere poate pierde token-ul valid.
- Recomandare: decizie pentru Main. Write-back-ul OAuth din copii trebuie serializat cu turul principal (de exemplu printr-un mutex pe config), sau copia trebuie să fie completă pe element. Documentația din `childParent` trebuie corectată indiferent de soluție. **DONE.**

**F4. Textul asistentului cu tool calls nu ajunge în istoricul Responses (ChatGPT și API key)**

- Loc: `internal/provider/openai_responses.go:392-402` (cale non-lite), `internal/provider/openai_responses.go:292-302` (cale lite, `buildChatGPTLiteInput`), `internal/provider/openai_responses_api.go:122-132`.
- Defect: când mesajul are tool calls, bucla întoarce `continue` înainte de ramura cu `messageContentText`, deci `message.Content` nu e trimis. Replay-ul Responses conține doar iteme `reasoning` (`openai_responses.go:627-632`), deci textul nu e restaurat din altă sursă. Specul nu menționează această excepție.
- Scenariu: modelul scrie „Citesc fișierul.” și apoi emite `function_call` pentru `read_file`. La runda următoare, textul lipsește din input. Modelul nu își vede propria frază, iar istoricul trimis diferă de ce a văzut utilizatorul. Se întâmplă la fiecare tură cu tool calls pe aceste protocoale.
- Recomandare: emite mesajul `assistant` (`output_text`) înainte de `function_call` când conținutul nu e gol, în toate cele trei locuri. Intenția trebuie confirmată de Main. Test: request cu text și tool call în același mesaj. **DONE.**

#### LOW

**F5. Tool calls rămase după `worker_done` sunt ignorate fără niciun rezultat**

- Loc: `internal/runtime/runtime.go:725-727` (`return nil` imediat după `worker_done`); bucla de la `runtime.go:549-738`.
- Defect: când `worker_done` setează `Completion`, bucla se oprește. Apelurile care urmează în același răspuns nu sunt executate și nu primesc niciun mesaj `tool`.
- Scenariu: copilul emite `[worker_done, shell]`. Comanda `shell` nu rulează. La resume, `SanitizeMessages` (`internal/session/session.go:510-535`) poate trunchia runda incompletă și elimină și rezultatul `worker_done` din istoric.
- Recomandare: pentru apelurile rămase, rezultat explicit (de exemplu `aborted`), sau refuz explicit al `worker_done` când nu e ultimul apel. Alegerea textului: Main. **DONE.**

**F6. `KillJob` cu timeout lasă jobul numărat în cap și exclus din verificarea de resume**

- Loc: `internal/runtime/jobs.go:494-502` (`killed=true`, la timeout returnează eroare fără ștergere din map); `jobs.go:113-118` (`runningLocked` numără `!finished`); `jobs.go:126` (`runningWorkerLocked` ignoră `killed`).
- Defect: după timeout, jobul rămâne cu `finished=false`. Ocupă un loc din `maxBackgroundJobs`, dar nu blochează relansarea unui worker cu același `session_id`, pentru că `runningWorkerLocked` exclude joburile `killed`.
- Scenariu: un copil care ignoră anularea mai mult de 10 secunde. Utilizatorul dă `kill` (eroare „did not stop”), apoi modelul relansează worker-ul cu același `session_id`. Două goroutine-uri scriu în același folder de sesiune (salvare întreg-fișier, ultimul câștigă) și pot produce două rapoarte.
- Recomandare: refuzul de resume trebuie să țină cont de goroutine-urile încă active, nu doar de `finished`. Contorul de cap poate rămâne cum e. **DONE.**

**F7. Acumulare pătratică a textului în parserul Anthropic (și în concatenarea din Chat)**

- Loc: `internal/provider/anthropic_stream.go:343-345` (la fiecare delta: decodare a câmpului complet, apoi recodare cu `mustJSON(previous + delta)`); `internal/provider/anthropic_stream.go:314` și `internal/provider/provider.go:922` (concatenare `+=`).
- Defect: costul total este O(n²) în lungimea textului unui bloc.
- Scenariu: un răspuns de circa 1 MB în zeci de mii de delta-uri produce gigaocteți de copiere în memorie. Impactul real nu e măsurat; regula proiectului cere optimizare doar la nevoie măsurată, deci severitatea rămâne LOW.
- Recomandare: un `strings.Builder` pe bloc, cu un singur `json.RawMessage` construit la `content_block_stop`. **DONE.**

**F8. Eroare SSE Google fără cod primește status HTTP fabricat 400**

- Loc: `internal/provider/google_stream.go:280-283`.
- Defect: `if status == 0 { status = 400 }` inventează un status, care intră în `RequestRejectedError` și în clasificarea de retry. Un 400 nu e reîncercat.
- Scenariu: un event de eroare Google, de tip 503 sau 429, fără câmpul `code`, eșuează imediat fără retry și cu status greșit în mesaj.
- Recomandare: fără status inventat. Eroare tipată cu status necunoscut, ca `anthropicStreamError`. **DONE.**

**F9. Builderul de input Responses este copiat în mai multe locuri**

- Loc: `internal/provider/openai_responses_api.go:90-148` aproape identic cu `internal/provider/openai_responses.go:360-418`; `internal/provider/openai_responses.go:260-339` (lite) repetă aceeași buclă pe roluri.
- Defect: logica pentru `system`, `user`, `assistant` (replay, `function_call`) și `tool` e copiată, deși regula proiectului cere reutilizare. Copiile au deja diferențe: `openai_responses.go:406` construiește conținutul `assistant` ca literal, în timp ce `openai_responses.go:136` (în cealaltă funcție) folosește `buildChatGPTMessageContent`.
- Scenariu: o corecție ca F4 trebuie făcută în trei locuri și poate diverge.
- Recomandare: un singur builder parametrizat cu tipul de text (`input_text` sau `output_text`) și cu flag pentru lite. **DONE.**

**F10. Transport HTTP nou pe fiecare apel OAuth și pe fiecare client nou, fără `IdleConnTimeout`**

- Loc: `internal/provider/openai_oauth.go:526` (`newHTTPClient` la fiecare `oauthPost`); `internal/provider/provider.go:210` (înlocuire `client.HTTP`), `:284`, `:354`, `:367`; `:384-393` (`newHTTPClient` fără `IdleConnTimeout` și fără `CloseIdleConnections` la înlocuire).
- Defect: fiecare transport păstrează conexiuni inactive până le închide serverul. `applyModel` construiește un client nou la fiecare schimbare de model, iar clientul vechi nu își închide conexiunile.
- Scenariu: comutări repetate de model sau refresh-uri OAuth repetate acumulează conexiuni TCP și goroutine-uri `readLoop`/`writeLoop` până la timeout-ul serverului.
- Recomandare: un singur transport partajat, sau `CloseIdleConnections` la înlocuirea clientului; `IdleConnTimeout` explicit. **DONE.**

**F11. Callback OAuth: `state` gol acceptat după finalizare; `state` greșit anulează login-ul**

- Loc: `internal/provider/openai_oauth.go:347-350` (compară cu `currentState()`); `internal/provider/openai_oauth.go:383-390` (`finish` golește `m.state`).
- Defect: după `finish`, `m.state == ""`. O cerere cu `?state=` gol trece verificarea și, dacă are și `code`, ajunge la schimbul de cod cu verifier-ul tentativei. Invers, orice cerere cu `state` greșit apelează `finish` și termină tentativa cu eroare.
- Scenariu: un proces local trimite `GET /auth/callback?state=x` și întrerupe login-ul. Sau, în fereastra de `Shutdown` de 5 secunde, trimite `?state=&code=<cod>`.
- Recomandare: respinge explicit `state` gol și nu apela `finish` pentru cereri cu `state` greșit; finalizează doar la cererea validă. **DONE.**

**F12. Răspunsul de token OAuth este decodat fără limită de citire**

- Loc: `internal/provider/openai_oauth.go:534` (`json.NewDecoder(response.Body).Decode(target)`).
- Defect: celelalte căi de citire din pachet au limită (`providerModelsBodyLimit`, `readErrorExcerpt`); aceasta nu.
- Scenariu: un răspuns anormal de mare de la endpoint-ul de token consumă memorie. Risc redus, deoarece endpoint-ul este de încredere.
- Recomandare: `io.LimitReader` cu o limită explicită. **DONE.**

**F13. Mesajele de refuz pentru copil vorbesc despre un utilizator care nu există**

- Loc: `internal/runtime/agent_orchestration.go:70-77` (`childHandler` returnează refuz fără utilizator); `internal/runtime/runtime.go:614` (`error: the user rejected this sudo command; try an alternative approach`) și `runtime.go:655` (`error: the user declined the secret input; ask the user how to proceed`).
- Defect: copilul primește instrucțiunea să întrebe utilizatorul, care nu poate răspunde într-un proces de worker.
- Scenariu: copilul emite `shell` cu `sudo`. Primește „the user rejected”, dar nu există utilizator de întrebat. Modelul poate bloca sau poate încerca soluții nepotrivite.
- Recomandare: text specific pentru copil, de exemplu „not available in workers”, sau refuz explicit înainte de prompt. Textul: decizie Main. **DONE.**

### Conflicte spec/cod (semnalate, nereconciliate)

- `specs/runtime/background-jobs.md:13` spune că job-ul păstrează parola sudo și secretul turei. `internal/runtime/jobs.go:202-204` și `:254` și `internal/tools/shell.go:459-470` le elimină. Vezi F1.

### Neverificate

- N1. Marker de context duplicat după crash și resume: `internal/runtime/runtime.go:872-923` (`writeContextMarker` pe ultimul mesaj `user` sau `tool`) combinat cu `runtime.go:382` (`sanitizeSession`). Nu am reprodus scenariul.
- N2. `nameSession` rescrie folderul în JSON brut (`internal/runtime/runtime.go:1408`). Sigur doar dacă `session.AutoName` produce numai caractere neutre în JSON. Nu am verificat `AutoName`.
- N3. Imagini Anthropic cu URL `http://` acceptate (`internal/provider/anthropic_messages.go:243-247`). Nu am găsit cerință în spec, deci nu e raportat ca defect.
- N4. Acumulare nelimitată a `partial_json` pentru `tool_use` (`internal/provider/anthropic_stream.go:336`). Limitată doar de durata fluxului, fără plafon total.
- N5. Erori ignorate: `internal/provider/google_stream.go:189` (`_ = json.Unmarshal` pe câmpul `thought`) și `internal/provider/openai_responses.go:518` (`mustJSON` ignoră eroarea de marshal). Valorile construite local nu pot eșua în practică.
- N6. Heuristica de sugestii de skill (`internal/runtime/skill_suggestion.go:327`) potrivește prefixul keyword-ului în token. Specul descrie comportamentul așa; nu e raportat ca abatere.
- N7. Acoperire de teste: nu am verificat dacă există teste pentru text și tool call în Responses (F4) sau pentru `content_filter` și `length` la nivel de runtime (F2). Am văzut doar numele funcțiilor de test.

### Fișiere citite

Non-test, în scop, integral:
- `internal/runtime/runtime.go`
- `internal/runtime/jobs.go`
- `internal/runtime/agent_orchestration.go`
- `internal/runtime/output_bound.go`
- `internal/runtime/worker_definition.go`
- `internal/runtime/update_check.go`
- `internal/runtime/skill_suggestion.go`
- `internal/runtime/doc.go`
- `internal/provider/provider.go`
- `internal/provider/openai_responses.go`
- `internal/provider/openai_responses_api.go`
- `internal/provider/openai_responses_protocol.go`
- `internal/provider/openai_chat_protocol.go`
- `internal/provider/protocol.go`
- `internal/provider/anthropic_messages.go`
- `internal/provider/anthropic_stream.go`
- `internal/provider/google_generate_content.go`
- `internal/provider/google_stream.go`
- `internal/provider/openai_oauth.go`
- `internal/provider/local_server.go`
- `internal/provider/doc.go`

Fragmente citite din afara scopului, doar pentru verificare:
- `internal/tools/shell.go` (170-210, 428-470)
- `internal/tools/read_file.go` (120-240)
- `internal/session/session.go` (386-400, 495-535)
- `internal/config/config.go` (563-569, 1200-1207)
- `internal/compaction/compaction.go` (229-318, prin grep)
- `specs/runtime/background-jobs.md`, `specs/runtime/core.md`, `specs/runtime/worker.md`, `specs/providers/usage.md`, `specs/providers/anthropic.md` (fragmente)
- `CLAUDE.md` (proiect și global), `git show HEAD:audit.md`

Teste: doar numele funcțiilor din `internal/provider/*_test.go` și `internal/runtime/*_test.go`.

## 2. Audit BlazeAI — config, connect, session, compaction, atomicfile, usage


- Data: 2026-12-21
- Repo: `/mnt/DATA/Work/AI/PROJECTS/BlazeAI`, HEAD `19c5f3a`, citire fără modificări, fără build în repo.
- Total: **0 CRITICAL, 0 HIGH, 3 MEDIUM, 7 LOW**.
- Verificări automate: nerulate (audit read-only, `Tests: none`).

### MEDIUM

#### 1. `/connect` catalog poate scrie `api_key` pe un provider fără cheie; configurația nu mai pornește

- `internal/connect/catalog.go:98-109`, `:122-123`, `:128`; `internal/config/config.go:581-587` (`SaveTo` validează doar referințele de model), `:1122-1125` (regula `auth_type none`), `:610` (`Validate` apelează `validateProviders`).
- Defect: `runCatalog` caută providerul existent doar după `Name` (`ProviderByName`), indiferent de `AuthType`. La „Replace API key? y" setează `existing.APIKey` pe un provider keyless (server local). `SaveTo` nu rulează `validateProviders`, deci scrierea reușește.
- Scenariu: utilizatorul creează un server local „Other" numit `deepseek` (keyless). Ulterior `/connect` → catalog → `deepseek` → „Replace API key? y" → cheie. Modelul e rezolvabil prin adapterul local existent, deci `Save` reușește. La pornirea următoare `LoadFrom` → `Validate` → `validateProviders` întoarce `provider "deepseek": api_key and oauth must be empty with auth_type none`; aplicația nu pornește până la editare manuală. Dacă `AddFavorite` eșuează după mutația în memorie, un `Save` ulterior din consolă persistă aceeași stare.
- Recomandare: în `runCatalog`, pentru un `existing` cu `AuthType` diferit de `""`/`api_key`, returnează eroare explicită înainte de orice mutație. Opțional, `SaveTo` rulează `validateProviders` înainte de scriere. Test: provider keyless cu același nume → eroare, config neschimbat.
- Remediere anterioară (audit item 4) acoperă doar favoritele; defectul pe provideri rămâne. **DONE.**

#### 2. Eroarea de scriere a `token-usage.json` oprește fiecare tură LLM a sesiunii

- `internal/session/usage.go:67-70` (JSON corupt → eroare), `:74-76` (eroare de citire), `:106-108` (eroare de scriere); `internal/runtime/runtime.go:467-477` (eroarea întoarsă din tură).
- Defect: `RecordUsage` întoarce eroare pentru fișier corupt sau ilizibil, iar runtime abandonează tura cu „cannot persist token usage report". Datele sunt analitică personală (`specs/sessions/storage.md`, secțiunea usage). Nu există reparare automată: fiecare apel reia același fișier.
- Scenariu: `token-usage.json` editat manual sau trunchiat, ori disc plin la scriere. Fiecare răspuns LLM ulterior din sesiune eșuează, inclusiv după `-r`, până la reparare manuală.
- Recomandare: decizie reservată Main: analitica să nu oprească tura (eroare vizibilă, tura continuă) sau comportamentul actual, documentat explicit în spec. Nu necesită fallback silențios. **DONE.**

#### 3. Scriere atomică duplicată fără `fsync` în cache-ul catalogului

- `internal/config/model_catalog_sync.go:299-318`; referință existentă: `internal/atomicfile/atomicfile.go:37-75` (CreateTemp, `Sync`, `Chmod`, `Rename`, `fsync` director).
- Defect: `syncModelCatalogFrom` reimplementează `atomicfile.Write` fără `Sync` pe fișierul temporar și fără `fsync` pe director. Încalcă regula de reutilizare și protecția de integritate oferită de `atomicfile`.
- Scenariu: cădere de curent după `os.Rename`, cu date neflushate: `model_catalog_cache.json` poate rămâne gol sau trunchiat. `LoadFrom` ignoră cache-ul invalid (autorizat), deci catalogul validat anterior se pierde silențios până la următorul sync.
- Recomandare: înlocuiește blocul `:299-318` cu `atomicfile.Write(cachePath, data, 0600)`; păstrează ordinea de validare și publicarea doar după validare. **DONE.**

### LOW

#### 4. Eroare de citire din consolă mascată ca „cancelled"

- `internal/connect/catalog.go:273-276` (`fmt.Errorf("%w: %w", ErrCancelled, err)` pentru orice eroare `ReadLine`); consumatori: `internal/console/console.go:3069-3071` (revine la meniu fără mesaj), `firstrun.go:127-128` („setup cancelled").
- Defect: erorile non-EOF (de ex. `scanner.Err()` în `internal/console/console.go:3280-3282`) sunt tratate ca anulare și nu sunt afișate. Celelalte căi (`catalog.go:100-102`, `:137-139`) întorc eroarea brută. Testul `internal/connect/connect_test.go:187-192` fixează comportamentul.
- Scenariu: citire stdin eșuată la „New ChatGPT account name" → consola revine la prompt fără explicație.
- Recomandare: întoarce eroarea brută ca în celelalte căi; `ErrCancelled` doar pentru EOF sau anulare explicită. Decizie Main, deoarece testul încorporează intenția actuală. **DONE.**

#### 5. Sesiune corupă sărită tăcut la `-r` și la listare

- `internal/session/session.go:716-720` (`LastInDir`), `:780-783` (`RecentInDir`), `:830-833` (`LastCleanInDir`).
- Defect: orice eroare de `Load` (JSON corupt, peste 100 MiB, `session.json` lipsă) face ca sesiunea să fie sărită fără avertisment; `-r` reia o sesiune mai veche.
- Conflict spec/cod: `specs/sessions/storage.md:23` spune „`-r` the newest regardless", fără excepție pentru fișiere corupte. Testul `internal/session/session_test.go:1243` fixează comportamentul actual. Decizie Main.
- Scenariu: `session.json` cel mai nou corupt (editare manuală greșită) → `-r` încarcă conversația anterioară, iar utilizatorul nu află că ultima sesiune a fost ignorată.
- Recomandare: eroare explicită la `-r` pentru cea mai nouă sesiune corupă, sau avertisment vizibil; alegerea e decizie Main. **DONE.**

#### 6. Mesaje sintetice identificate doar prin prefix de conținut

- `internal/compaction/compaction.go:556` (`RebuildForResume` elimină orice mesaj al cărui conținut începe cu `=== SESSION SUMMARY ===`), `:375` (`syntheticSkillsLine` citește orice mesaj cu același prefix).
- Defect: identificarea nu verifică `Role == "system"`. Mesaje `tool` sau `user` cu acel prefix sunt eliminate la resume; `syntheticSkillsLine` poate prelua o linie „Skills loaded before compaction" dintr-un rezultat de tool.
- Scenariu: `read_file` pe un fișier care începe cu marcajul → la `-r` rezultatul dispare din istoric fără semnalare.
- Recomandare: condiție `msg.Role == "system"` în ambele locuri; test: mesaj `tool` cu prefix rămâne în istoric. **DONE.**

#### 7. Captura brută urmează symlink-uri; modul și nume neverificate

- `internal/session/raw_capture.go:22-26`: `filepath.Join(folder, filename)` fără validare; `os.O_CREATE|os.O_WRONLY|os.O_TRUNC` fără `O_NOFOLLOW` sau `O_EXCL`; modul `0600` doar la creare.
- Defect: remediere anterioară (audit item 12) rămasă parțială. Folderul gol e respins acum (`:23-25`), dar un symlink preexistent `llm-raw.json` e urmat și trunchiat, iar un fișier existent păstrează modul vechi.
- Scenariu: în folderul sesiunii există un symlink spre un fișier al utilizatorului → captura brută îl suprascrie. Risc redus: folderul e `0700` și apelanții pasează constanta `llm-raw.json`.
- Recomandare: refuz la symlink (`O_NOFOLLOW` sau `Lstat`), `filename` acceptat doar ca nume de bază, mod forțat la `0600`. **DONE.**

#### 8. Permisiuni inconsecvente pentru date sensibile

- `internal/config/model_catalog_sync.go:196`: `os.MkdirAll(dir, 0755)` pentru directorul de configurare, creat la sincronizare dacă lipsește; comparativ, `internal/config/config.go:544` și `:586` folosesc `0700`.
- `internal/compaction/compaction.go:313`: `summary.md` scris cu `0644`, deși `session.json` e `0600` și conține același tip de conținut.
- Defect: directorul de configurare poate fi citibil de alți utilizatori; conținutul rezumatului e protejat doar de folderul sesiunii `0700`.
- Recomandare: `0700` pentru director și `0600` pentru `summary.md`, consistent cu restul. **DONE.**

#### 9. Cheie API trimisă pe endpoint custom fără validare de schemă

- `internal/connect/catalog.go:152-156` (endpoint acceptat ca introdus); `internal/config/config.go:1079-1081` (`validateProviders` verifică doar că endpointul nu e gol).
- Defect: un endpoint `http://…` pentru un provider cu `api_key` trimite cheia în clar. Keyless-ul local folosește legitim `http`, deci regula trebuie să fie condiționată de `auth_type`.
- Scenariu: utilizatorul tastează `http://api.exemplu.ro/v1` → cheia ajunge în clar pe rețea.
- Recomandare: decizie Main: cerință `https` pentru provideri cu cheie (excepție explicită pentru `none`), sau acceptare documentată. **DONE.**

#### 10. Documentație în conflict cu spec și cod: verificarea din `connect`

- `internal/connect/doc.go:5-9` afirmă că orice cale verifică modelul cu o cerere reală de streaming și că nimic nu se salvează fără verificare.
- `specs/providers/connect.md:4` și `:33` restrâng verificarea la modelele locale; codul confirmă: `internal/connect/catalog.go:114-128` și `:160-178` nu verifică.
- Conflictul se semnalează, nu se reconciliază. Decizie Main: corectarea documentației sau extinderea verificării. **DONE.**

### Neverificate

- `internal/config/model_catalog.go:306`: `url.PathEscape(modelName)` la substituirea `{model}` escapează `/` din numele de model. Efectul depinde de șabloanele reale din catalogul remote, pe care nu le-am verificat (fără acces la catalogul live).
- `internal/config/config.go:674-694`: `worker_reasoning` fără `worker_model` este ignorat tăcut. Nu e clar dacă `specs/providers/model-roles.md` cere eroare; spec-ul spune „unset fields inherit". Întrebare pentru Main.
- `internal/config/config.go:1200-1243`: pointerii întorși de `ProviderByName`/`ProviderByPrefix` pot deveni stale după `append`. Apelanții din afara scope (`internal/provider/provider.go:296-301`, `internal/connect/catalog.go:194-198`) nu au fost verificați pentru aliasing real. Contractul single-goroutine e documentat; nu raportat ca defect.
- `internal/config/config.go:371-379`: `ReloadModelAdapters` înlocuiește `RemoteCatalog` cu `nil` dacă cache-ul devine invalid între timp. Comportamentul e autorizat, dar impactul în runtime nu a fost verificat.

### Remedieri anterioare (audit `HEAD:audit.md`)

- Item 4 (favorite nerezolvabile): remediat pentru favorite (`AddFavorite` și `SaveTo` validează referințele). Incomplet pentru provideri: vezi finding 1.
- Item 7 (concurență): contract documentat, neschimbat; nu re-raportat.
- Items 10, 11, 13, 16, 17, 18, 19, 20: remediate, verificat în cod.
- Item 12 (captura brută și usage): parțial, vezi finding 7. Scrierea usage folosește acum `atomicfile`.
- Item 14 (încărcare completă a sesiunilor): `LastInDir` și `RecentInDir` încarcă până la primul rezultat valid; `LastCleanInDir` încă încarcă secvențial până la prima sesiune curată. Nu raportat (performanță, fără măsurătoare).
- Item 15 (`cancelled` vs `ErrCancelled`): parțial, regresie în sens opus. Vezi finding 4.

### Fișiere citite

- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/config/config.go` (integral)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/config/model_catalog.go` (integral)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/config/model_catalog_sync.go` (integral)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/config/doc.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/connect/catalog.go` (integral)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/connect/connect.go` (integral)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/connect/local.go` (integral)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/connect/doc.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/session/session.go` (integral)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/session/usage.go` (integral)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/session/raw_capture.go` (integral)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/session/doc.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/compaction/compaction.go` (integral)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/compaction/doc.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/atomicfile/atomicfile.go` (integral)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/usage/usage.go` (integral)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/usage/doc.go`
- Consumatori citați: `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/runtime/runtime.go` (fragmente), `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/console/console.go` (fragmente), `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/firstrun.go` (fragmente)
- Teste (doar nume și fragmente, pentru acoperire): `internal/config/*_test.go`, `internal/connect/connect_test.go`, `internal/session/session_test.go`, `internal/compaction/compaction_test.go`, `internal/atomicfile/atomicfile_test.go`, `internal/usage/usage_test.go`
- Specificații: `specs/specs.md`, `specs/platform/config.md`, `specs/catalog/catalog.md`, `specs/providers/connect.md`, `specs/providers/model-roles.md`, `specs/sessions/storage.md`, `specs/sessions/compaction.md`
- Proiect: `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/CLAUDE.md` (reguli obligatorii)

## 3. Audit 3 — tools, daemons, headless, workerdef, helpers


- Dată: 2026-12-21
- Repo: `/mnt/DATA/Work/AI/PROJECTS/BlazeAI`, HEAD `19c5f3a`, citire fără modificări.
- Total: **0 CRITICAL, 1 HIGH, 3 MEDIUM, 9 LOW**.
- Predhodente: majoritatea finding-urilor din `audit.md` (HEAD) din scope sunt reparate în cod și nu sunt re-raportate. Excepție nereparată: `append_note` (vezi secțiunea Predhodente).

### HIGH

#### 1. Shell: așteptarea după kill blochează la infinit dacă un descendent iese din grupul de procese
- Locație: `internal/tools/shell.go:224-233`; `internal/tools/shell_process_linux.go:30` (NOTE recunoaște escape-ul din grup, nu și blocajul).
- Defect: `stdout`/`stderr` sunt `io.Writer` non-`*os.File` (`shell.go:214-215`), deci `cmd.Wait` așteaptă și goroutinele de copiere, care se termină doar la EOF pe pipe. La timeout sau abort, `killShellCommand` omoară doar grupul (`shell.go:232`), apoi `<-done` (`shell.go:233`) așteaptă fără limită. Un proces care a apelat `setsid` a ieșit din grup și poate ține pipe-ul deschis.
- Scenariu: comanda `setsid python -m http.server 8000` (sau `setsid nohup ...`) — shellul iese, dar pipe-ul rămâne deschis. Apelul nu revine până la deadline; apoi kill nu ucide nepotul, iar `<-done` blochează definitiv turul. Timeout-ul (30–600 s) și abort-ul utilizatorului nu mai au efect; agentul rămâne blocat până la oprirea procesului.
- Recomandare: setează `cmd.WaitDelay` (Go ≥ 1.20) la o valoare scurtă, astfel încât `Wait` să revină după închiderea shellului chiar cu pipe-uri deschise; sau citește pipe-urile cu goroutine proprii și deadline. Adaugă test cu un descendent `setsid`. **DONE.**

### MEDIUM

#### 2. Scheduler: minut ratat când procesarea unui eveniment trece peste granița minutului
- Locație: `internal/daemons/scheduler.go:249-251` (tick calculat din ceasul la fiecare iterație), `:296-302` (finish), `:326` (`cleanupTransientSession` → `os.RemoveAll`).
- Defect: `tick := nextMinuteBoundary(time.Now())` se recalculează la începutul fiecărei iterații, nu se avansează din ținta timerului. Dacă procesarea unui eveniment (finish, timeout, reload, spawn) se termină după granița minutului, `nextMinuteBoundary` întoarce minutul următor, iar minutul curent nu mai e evaluat. `timer.Stop()` aruncă și o eventuală valoare deja livrată în `timer.C`.
- Scenariu: un daemon non-persistent cu sesiune mare se termină la 10:00:59.8; `RemoveAll` durează 0.5 s; la 10:01:00.1 bucla calculează `tick = 10:02`. Daemon-urile programate pentru 10:01 nu pornesc și nu apare nicio linie în journal.
- Recomandare: păstrează granița următoare ca stare a buclei și avansează-o doar când timerul s-a declanșat; `due` se calculează din acea valoare. **DONE.**

#### 3. write_file și replace_block înlocuiesc un symlink cu fișier obișnuit
- Locație: `internal/tools/write_file.go:123-128`; `internal/tools/replace_block.go:201-206`, `:258-263`; `internal/atomicfile/atomicfile.go` (`os.Rename` peste calea țintă; documentat: „an existing symlink at path is not followed but replaced”).
- Defect: `os.Stat`/`os.ReadFile` urmăresc symlink-ul, dar scrierea atomică face rename peste calea symlink-ului. Link-ul dispare, ținta rămâne neschimbată, iar tool-ul răspunde `ok`. Specificația `specs/tools/tools.md` nu tratează symlink-urile.
- Scenariu: `~/.bashrc` este symlink către `~/dotfiles/.bashrc`. `replace_block` pe `~/.bashrc` returnează `ok: 1 block(s) replaced`; `~/.bashrc` devine fișier obișnuit cu conținutul nou, iar `~/dotfiles/.bashrc` rămâne vechi. Modificarea se pierde la următoarea sincronizare.
- Recomandare: rezolvă calea cu `filepath.EvalSymlinks` înainte de scriere (scrie în ținta reală) sau returnează eroare explicită pentru symlink. Completează specificația și adaugă test. **DONE.**

#### 4. Numele fișierului de raport worker poate depăși limita sistemului de fișiere
- Locație: `internal/tools/worker_tools.go:143-145` (validare: doar „litere sau cifre”), `:176-184` (`WorkerReportName`, fără limită de lungime); `internal/runtime/agent_orchestration.go:663` (calea), `:633-635` (eroarea întoarsă părintelui).
- Defect: `WorkerReportName` păstrează primele 10 cuvinte fără plafon de octeți. Un cuvânt de peste 255 de caractere sau zece cuvinte lungi depășesc `NAME_MAX`, iar `atomicfile.Write` eșuează.
- Scenariu: worker-ul apelează `worker_done` cu `outcome` care conține un identificator lung de 300 de caractere. Raportul nu se salvează, `workerReportBody` întoarce eroare, iar rezultatul de succes al worker-ului se pierde.
- Recomandare: limitează slug-ul în `WorkerReportName` la un plafon de octeți (de ex. 80), tăiat la limita de cuvânt; adaugă test cu outcome lung. **DONE.**

### LOW

#### 5. Footer-ul de rulare devine multi-linie dacă eroarea conține newline
- Locație: `internal/daemons/runlog.go:170` (`error: %s`, scris brut), `:156-173`; `internal/daemons/run.go:151`, `:160` (`errors.Join`); `internal/daemons/scheduler.go:134-163` (`hasFinalFooter`), `:177-189`.
- Defect: `hasFinalFooter` cere ca fiecare linie după marcaj să înceapă cu un prefix cunoscut. O continuare de eroare multi-linie nu respectă regula, deci footer-ul nu e recunoscut.
- Scenariu: un turn eșuează cu eroare de furnizor care conține newline și apoi expiră timeout-ul. Scheduler-ul adaugă un al doilea footer `status: timeout`, iar logul are două footere.
- Recomandare: aplatizează newline-urile din valoarea `error:` înainte de scriere, ca `journalf` (`scheduler.go:50-56`). **DONE.**

#### 6. Fallback mort: `retain < 1` → `defaultRetain`
- Locație: `internal/daemons/scheduler.go:318-321`; `internal/daemons/run.go:142-145`.
- Defect: `parseDefinition` garantează `retain >= 1` (`daemons.go:214`), deci ramura e moartă. CLAUDE.md interzice fallback-urile.
- Recomandare: elimină ramurile. Dacă o `Definition` poate fi construită altfel, returnează eroare. **DONE.**

#### 7. replace_block citește și recitește fișierul fără limită de dimensiune
- Locație: `internal/tools/replace_block.go:201` (`os.ReadFile`), `:153` (`checkFileUnchanged`), `:205` (copie în `string`).
- Defect: `read_file` limitează la 300 KB, `replace_block` nu are plafon. Un fișier de câțiva GB este încărcat integral, copiat ca string și reconstruit la splice; consumul de memorie crește de câteva ori.
- Recomandare: plafon de dimensiune cu eroare explicită, ca în `read_file` (`read_file.go:237-243`). **DONE.**

#### 8. web_fetch: blocul `<pre>` ocolește filtrul elementelor eliminate sau ascunse
- Locație: `internal/tools/web_fetch.go:252-256` (`rawText` pe `<pre>`); filtrul se aplică doar la nodul `pre` (`:248`).
- Defect: `rawText` include textul copiilor `<script>`, `<style>` și al elementelor ascunse, deși restul paginii le elimină.
- Scenariu: `<pre><script>…</script></pre>` sau `<pre><span style="display:none">…</span></pre>` ajunge la model.
- Recomandare: la `pre`, parcurge copiii cu aceeași regulă ca `walk` (`webFetchDropped`, `isHidden`). **DONE.**

#### 9. web_fetch: eroarea `mime.ParseMediaType` este ignorată
- Locație: `internal/tools/web_fetch.go:107-110`.
- Defect: fără `Content-Type`, `mediaType` este `""` și mesajul devine `error: unsupported content type ` (gol).
- Recomandare: mesaj explicit pentru lipsa `Content-Type`. **DONE.**

#### 10. web_search: zero rezultate pot fi raportate ca „blocked”
- Locație: `internal/tools/web_search.go:155-157`.
- Defect: euristica caută textul `No results` în HTML. O pagină DDG fără rezultate, dar fără acest text (altă limbă, markup schimbat), produce eroarea „blocked or challenged” în loc de `no results`. Blocarea reală e deja detectată după status (`web_search.go:129-131`).
- Recomandare: bazează clasificarea pe status; zero rezultate fără euristică text. **DONE.**

#### 11. Promptul din stdin nu are limită
- Locație: `internal/headless/args.go:107` (`io.ReadAll(stdin)`).
- Defect: un flux de intrare mare intră integral în memorie și apoi în promptul LLM, fără plafon și fără mesaj clar.
- Recomandare: plafon explicit cu eroare sau documentarea limitei. **DONE.**

#### 12. Ramuri redundante pentru Reasoning
- Locație: `internal/headless/settings.go:70-74`.
- Defect: ambele ramuri fac `settings.Reasoning = def.Effort`; echivalent cu `if def.Model != "" || def.Effort != ""`.
- Recomandare: simplifică. **DONE.**

#### 13. Parametrul `workDir` din `helpers.Available` este ignorat
- Locație: `internal/helpers/helpers.go:117` (`Available(statuses []Status, _ string)`); documentația spune „relevant to the current project”.
- Defect: parametrul nu este folosit; contractul din comentariu nu corespunde implementării.
- Recomandare: elimină parametrul sau implementează filtrarea și apelul. **DONE.**

### Predhodente

- Verificate ca reparate (nu re-raportate): #5 (prune exempt `headless/run.go:59`), #6 (nume daemon `daemons.go:34,156`), #17 (etichete shell `shell.go:234-237`), #18 (marcaj footer `scheduler.go:141`), #19 (goroutine shutdown `scheduler.go:402-412`), #20 (`journalf` `scheduler.go:50-56`), #21 (erori runlog `runlog.go:44-54,156`), #22 (nil/count `web_fetch.go:72-74`, `web_search.go:54-59`), #23 (purpose worker `worker_tools.go:66-68`), #24 (`kill` opțional `jobs_tool.go:56`), #25 (over-cap căutare `web_search.go:96-98`), #37 (ErrDot `helpers.go:88`), ranged read `read_file.go:268-346`, scriere atomică `write_file.go:128`, `replace_block.go:261`.
- Nereparat (din `audit.md` LOW #24, nerevenit): `internal/tools/append_note_tool.go:80` citește integral `notes.md` la fiecare append și `:89-95` numără header-ele; creștere pătratică nelimitată. Nu e inclus în totalurile de mai sus.

### Lacune de teste

- `internal/tools/shell_test.go`: niciun test pentru un descendent `setsid` care ține pipe-ul (finding 1).
- Niciun test de symlink în `write_file`/`replace_block` (căutare după `Symlink` în `internal/tools/*_test.go`: fără rezultate; finding 3).
- `internal/tools/worker_tools_test.go:217`: `TestWorkerReportName` acoperă doar cazuri scurte (finding 4).
- `internal/daemons/scheduler_test.go`: 5 teste; există `TestNextMinuteBoundary`, dar niciun test al continuității tick-ului când un eveniment trece granița minutului (finding 2).

### Neverificate

- N1. Cron și ora de vară: `internal/daemons/cron.go:160-176` compară ora locală de perete; un slot în golul de trecere la ora de vară (ex. 02:30) nu se potrivește niciodată în acea zi. Nu am verificat dacă e comportament intenționat; specificația spune „matched in local time”.
- N2. `internal/daemons/run.go:266-271`: dacă `RunWake` întoarce nil fără să consume notificarea, bucla de așteptare ar putea rula infinit. Depinde de `runtime.runTurnLoop` (necitit, în afara scope-ului).
- N3. Finding 1 (blocaj la `setsid`): demonstrat prin citirea codului și a semanticii `exec.Cmd.Wait` din Go; nu am rulat un test de reproducere.
- N4. Finding 2 (tick ratat): depinde de timing; din cod, mecanismul e clar, dar frecvența nu e măsurată.

### Fișiere citite

În scope (non-test, complet):
- `internal/tools/`: `append_note_tool.go`, `compact_tool.go`, `doc.go`, `jobs_tool.go`, `read_file.go`, `replace_block.go`, `shell.go`, `shell_process_linux.go`, `skill_tools.go`, `sudo_validate.go`, `tool_docs.go`, `tool_result.go`, `tools.go`, `web_fetch.go`, `web_search.go`, `worker_tools.go`, `write_file.go`
- `internal/daemons/`: `cron.go`, `daemons.go`, `doc.go`, `run.go`, `runlog.go`, `scheduler.go`
- `internal/headless/`: `args.go`, `retention.go`, `run.go`, `settings.go`
- `internal/workerdef/workerdef.go`
- `internal/helpers/`: `helpers.go`, `doc.go`

Teste (nume și grep, nu citire completă): `internal/tools/*_test.go`, `internal/daemons/*_test.go`.

Context în afara scope-ului (fragmente): `specs/specs.md`, `specs/tools/tools.md`, `specs/daemons/daemons.md`, `specs/runtime/exec.md`, `internal/atomicfile/atomicfile.go`, `internal/runtime/jobs.go` (`WakePending`, `RunWake`), `internal/runtime/agent_orchestration.go:633-680`, `internal/runtime/runtime.go:290-300,572,640-642`, `internal/config` (grep `Keys.Brave`/`Keys.Serper`), `audit.md` din HEAD.

## 4. Audit 4: internal/console/ și internal/telegram/


Scope: `internal/console/`, `internal/telegram/` (non-test). Mod: read-only. Data: 2026-12-21, HEAD `19c5f3a`.
Verificare: fiecare finding confruntat cu sursa; `file:line` verificate. Nicio rulare de teste/build (read-only).

### Rezumat

- CRITICAL: 0
- HIGH: 2
- MEDIUM: 4
- LOW: 9
- Conflicte spec/cod (semnalate, nereconciliate): 3
- Neverificate: vezi secțiunea finală

### Findings

#### 1. HIGH — Watcher-ul ESC citește stdin în timpul aprobării sudo și pierde tastele

- Fișiere: `internal/console/console.go:3009` (`runAgentRun` pornește `newTurnAbortWatcher(os.Stdin)` pe durata întregii ture), `internal/console/turn_input_unix.go:70-96` (goroutine cu `unix.Read(fd, buf)` pe stdin, din 10 ms în 10 ms), `internal/console/console.go:1811-1825` (`RequestSudoApproval` → `readApprovalLine`), `internal/console/reader.go:136-150` și `:246-248` (`ReadApprovalLine`/`openApprovalTTY` citesc din `/dev/tty`).
- Defect: aprobarea sudo se apelează din goroutine-ul turei (runtime → `Handler.RequestSudoApproval`), deci în timp ce watcher-ul e activ. Watcher-ul și `ReadApprovalLine` citesc același terminal prin două descriptori (stdin și `/dev/tty`). `Feed` aruncă orice octet care nu e ESC, deci caracterele deja citite de watcher nu ajung niciodată la prompt. Nimic nu oprește watcher-ul pe durata promptului (nu există pauză/suspendare în `turn_input_unix.go`).
- Scenariu: utilizatorul tastează `y` + Enter la „Execute with sudo?”. Watcher-ul citește o parte din octeți (cel mai probabil octetul următor după poll-ul de 10 ms), prompt-ul nu primește răspunsul, rămâne blocat până la alte taste sau comanda e refuzată. Dacă utilizatorul apasă ESC ca să refuze, watcher-ul îl interpretează ca abort și anulează întreaga tură (`turnKeyAbort` → `cancel()`), nu doar promptul. Specul `specs/console/console.md:20-21` nu tratează suprapunerea.
- Recomandare: pune watcher-ul pe pauză (flag sub mutex, watcher-ul nu mai citește stdin cât timp promptul de aprobare/secret e activ, apoi reia) sau mută promptul pe același descriptor ca watcher-ul. Adaugă test de integrare cu pty (sau cel puțin test care verifică pauza). **DONE.**

#### 2. HIGH — Activitatea Telegram și notificările depășesc 4096 caractere; send-ul eșuat oprește bridge-ul

- Fișiere: `internal/telegram/handler.go:591-596` (`buildActivityMessage` unește TOATE liniile fără limită), `:481-525` (`flushActivityNow`, edit apoi send), `:549-553` (`setErrLocked`), `:130-146` (`FinishTurn` returnează `h.lastErr`), `internal/telegram/telegram.go:359-368` (`runTurn`: `flushErr` → `l.fatal`), `:377-381` (reply `"error: " + turnErr.Error()` fără limită), `:190-195` (oprire la fatal).
- Defect: liniile de activitate se acumulează pe toată tura (resetate doar în `BeginTurn`, `handler.go:113-117`) și nu sunt trunchiate. Eșecul de trimitere (`SendMessage`/`EditMessage` peste limita Bot API de 4096 caractere, extern, neverificat în repo) setează `lastErr`; `FinishTurn` îl returnează; `runTurn` îl trimite pe canalul `fatal`; `runPolling` iese cu eroare și procesul se oprește. Același lanț pentru `sendNotice` (`handler.go:527-547`, folosit de `OnSystem` cu texte de job nelimitate, `handler.go:156-158`) și pentru răspunsul de eroare al turei (`telegram.go:377`, de ex. corpul unei erori de provider).
- Scenariu: o tură lungă cu ~40-50 apeluri de tool (fiecare linie ~90 caractere) produce o activitate peste 4096 caractere. Edit-ul eșuează, send-ul eșuează, bridge-ul iese la sfârșitul turei. Serviciul rămâne oprit până la restart, iar utilizatorul nu primește răspunsul.
- Recomandare: limitează mesajul de activitate (păstrează ultimele N linii sau ultimele ≤4096 caractere, cu marcaj „… n linii anterioare”), trunchiază textele de eroare/notificare la limita de mesaj, și tratează eșecul unui mesaj de transport ca eroare locală a mesajului, nu ca fatal pentru bridge. Test lipsă: activitate și eroare de peste 4096 caractere. **DONE.**

#### 3. MEDIUM — Oprirea fatală a polling-ului așteaptă tura activă fără să o anuleze

- Fișier: `internal/telegram/telegram.go:190-195` (`runPolling`).
- Defect: când `loop.run` returnează eroare (de ex. `getUpdates` cu 401, eroare non-retryable), `runPolling` așteaptă `<-loop.turn.done` fără să apeleze `loop.turn.cancel()`. Contextul turei e derivat din contextul procesului, care nu e anulat.
- Scenariu: o tură rulează comenzi shell când polling-ul moare. Procesul așteaptă până la finalul turei (potențial minute, cu timeout-uri de provider), iar tura continuă să ruleze tool-uri cu side-effect-uri fără răspuns către chat. Specul `specs/telegram/telegram.md` spune că erorile de autentificare „terminate”.
- Recomandare: înainte de `<-loop.turn.done`, apelează `loop.turn.cancel()` când `loop.turn != nil`. **DONE.**

#### 4. MEDIUM — Race: acțiunile de shortcut scriu starea agentului în timp ce ticker-ul de lane o citește

- Fișiere: `internal/console/lineedit.go:239-241` și `:355-361` (`runAction` rulează fără `e.mu`), `internal/console/console.go:2802-2827` (`shortcutNextFavoriteModel`, `shortcutCycleReasoning`) și `:690-703` (`refreshContextMax` scrie `c.contextMax`), `internal/console/console.go:403-455` (`buildStatusBar` citește `Agent.ModelID`, `Agent.ReasoningLevel`, `c.contextMax`), `internal/console/lineedit.go:960-967` (`RefreshLane` sub `e.mu`), `internal/console/jobs.go:241-258` (ticker-ul apelează `RefreshLane` de pe alt goroutine).
- Defect: `buildStatusBar` rulează în `renderBody` (sub `e.mu`), chemat de ticker. Shortcut-urile scriu `Agent.ModelID`, `Agent.ReasoningLevel`, `contextMax` din goroutine-ul editorului, fără `e.mu` și fără `outMu`. Nu există sincronizare între cele două.
- Scenariu: există cel puțin un job de fundal listat și utilizatorul apasă Ctrl+\ sau Ctrl+]. Ticker-ul (1 Hz) citește `ModelID` exact când e scris. Race-ul e detectat de `go test -race` și poate produce un string citit parțial.
- Recomandare: execută mutațiile de shortcut sub `e.mu` sau sub `outMu`, sau fă ca ticker-ul să ceară reîmprospătarea prin canalul de wake în loc să randeze direct. Test: shortcut concurent cu `tickJobLanes` sub `-race`. **DONE.**

#### 5. MEDIUM — Ctrl+Up/Down în timpul turei modifică Config și Compactor din alt goroutine

- Fișiere: `internal/console/console.go:3040-3042` (tasta ajunge în select-ul de pe goroutine-ul consolei, cât timp `run(ctx)` rulează pe altul), `:2895-2903` (`turnContextThreshold`), `:2909-2919` (`setContextThreshold` scrie `c.Agent.Config.Compaction.MaxContextTokens` și apelează `Config.Save()`; `c.Agent.SetMaxContextTokens` → `internal/runtime/runtime.go:211-213` → `Compactor.SetMaxContextTokens`).
- Defect: CLAUDE.md (regula single-goroutine) cere ca `Config` și managerul de compactare să fie folosite serializat de apelant. Aici tura rulează concurent cu mutarea și salvarea config-ului. Doc-ul `turnContextThreshold` spune doar că nu repictează editorul.
- Scenariu: utilizatorul apasă Ctrl+Down în timp ce tura citește pragul de compactare sau serializează config-ul pentru un apel de provider. Race pe `int`/struct și `Save()` poate serializa config-ul în mijlocul unei modificări.
- Recomandare: pune schimbarea pragului în coadă și aplic-o între ture (sau pe goroutine-ul turei), sau documentează explicit excepția față de contractul single-goroutine și serializează accesul. **DONE.**

#### 6. MEDIUM — `bridge.json` cu `bot_token` nu e verificat pentru permisiuni când nu există `sudo_password`

- Fișier: `internal/telegram/config.go:94-107` (verificarea modului 0600 e doar în blocul `if cfg.SudoPassword != ""`).
- Defect: `bot_token` (credențial complet al botului) se acceptă la încărcare indiferent de modul fișierului. Un `bridge.json` 0644 (umask implicit) e acceptat și citibil de alți utilizatori locali.
- Scenariu: pe o mașină multi-user, un alt utilizator citește `bridge.json` și preia botul (poate trimite comenzi sau citi mesaje către chat). Testele `config_test.go` scriu mereu 0600, deci nu prind cazul.
- Recomandare: cere modul 0600 pentru `bridge.json` întotdeauna (sau scrie fișierul la 0600 și refuză mod mai lax), nu doar când există `sudo_password`. Notă: specul `specs/telegram/telegram.md` [X] „Sudo approval” impune 0600 doar pentru `sudo_password`; schimbarea specului e decizie a proprietarului. **DONE.**

#### 7. LOW — `finishTurn` scrie în output fără `outMu`

- Fișier: `internal/console/console.go:2785-2797` (`finishTurn`: `Fprintln`, `closeOutputLine`, `lineOpen`), concurent cu ticker-ul de lane care poate redesena bara fixată sub `outMu` (`jobs.go:241-258`, `console.go:595-615`).
- Defect: scrierile sunt făcute fără lock, după ieșirea din `runAgentRun`, dar înainte de `finishStatusBar`, deci bara e încă fixată.
- Scenariu: tick-ul de 1 s cade în fereastra dintre eroarea de tură și `finishStatusBar`; secvențele DECSTBM/save-restore cursor se intercalează cu linia de eroare și cursorul ajunge la poziție greșită.
- Recomandare: ține `outMu` pe tot corpul `finishTurn` (sau dezactivează pin-ul înainte de scrieri). **DONE.**

#### 8. LOW — `settle()` blochează polling-ul până la trimiterea răspunsului turei

- Fișier: `internal/telegram/telegram.go:225-240` (`settle` așteaptă `<-l.turn.done` la linia 229), față de `:359-368` și `:379` (idle închis înainte de reply, `done` închis după trimiterea reply-ului).
- Defect: contrar comentariului „so the wait is short” și doc-ului „idle closes … so input is accepted without waiting for the network”, `settle` așteaptă și trimiterea reply-ului (până la 35 s timeout HTTP).
- Scenariu: reply-ul de final de tură e lent; `/stop` sau mesajele noi sunt citite cu întârziere.
- Recomandare: `settle` să aștepte doar `idle`; `done` să fie așteptat doar la oprire (în `runPolling`). **DONE.**

#### 9. LOW — Erorile de trimitere a notificărilor între ture se pierd

- Fișiere: `internal/telegram/handler.go:527-547` (`sendNotice` setează `lastErr` și în afara turei), `:113-119` (`BeginTurn` resetează `lastErr`), `:130-146`.
- Defect: `sendNotice` apelat cu `h.active == false` (notificările de job, `runtime/jobs.go:382-385`) memorează eroarea, dar nimeni n-o citește: `FinishTurn` nu rulează, iar `BeginTurn` o șterge. Eroarea e înghițită tăcut.
- Recomandare: loghează eroarea sau păstreaz-o până la următorul `FinishTurn`, nu o șterge la `BeginTurn` fără raportare. **DONE.**

#### 10. LOW — `connectModel` returnează `"cancelled"` în loc de sentinela `connect.ErrCancelled`

- Fișier: `internal/console/console.go:3186-3191`.
- Defect: EOF la „Switch to … ? [Y/n]” întoarce `fmt.Errorf("cancelled")`. `handleCommand` (`console.go:3069-3071`) compară cu `connect.ErrCancelled`, deci mesajul „cancelled” e afișat în roșu. Abaterea față de fix-ul #15 din auditul anterior (sentinelă) e doar în consolă.
- Recomandare: returnează `connect.ErrCancelled` (sau `io.EOF` tratat ca anulare). **DONE.**

#### 11. LOW — Editorul de linie folosește 80 de coloane implicit și păstrează dimensiunea veche; mesaj plain în afara excepției

- Fișiere: `internal/console/lineedit.go:85` (`cols: 80` implicit), `:597-616` (`updateSize` păstrează dimensiunea anterioară la eroare, afișează o dată `line editor: cannot get terminal size` în output, `:607`).
- Defect: CLAUDE.md autorizează 80 de coloane doar pentru layout-ul barei de status, nu pentru cursor math-ul editorului; și autorizează linie plain doar pentru bară („does not authorize plain-line output anywhere else”). Aici ambele apar în afara excepției.
- Scenariu: `GetSize` eșuează (rar); cursor math-ul folosește 80 sau dimensiunea veche și redesenarea frame-ului se decalează.
- Recomandare: decizie a proprietarului: fie amendament în CLAUDE.md, fie eroare explicită la dimensiune necunoscută. **DONE.**

#### 12. LOW — Fix-ul anterior #28 e incomplet: `reader_input_unix.go` mai comută flag-urile per octet

- Fișier: `internal/console/reader_input_unix.go:38-50` (`tryReadTerminalByte`) și `:89-101` (`readTerminalByte`): `F_GETFL`/`F_SETFL(O_NONBLOCK)`/restaurare la fiecare octet.
- Defect: `LineEditor` a fost reparat (flag-ul de sesiune, `lineedit_unix.go`), dar căile de citire pentru aprobări și input ascuns (`/dev/tty`) rămân per octet. Recomandarea anterioară era „setează o dată per sesiune”.
- Recomandare: setează O_NONBLOCK o dată pe durata `readLineCore` și restaurează la ieșire (ca în `enterRaw`). **DONE.**

#### 13. LOW — Secvențele SS3 (ESC O …) introduc „O” + litera în buffer

- Fișier: `internal/console/lineedit_keys.go:123-127` (`readEscape`: pentru `b != '['` ramura trimite octetul la `keyForByte`).
- Defect: în modul „application cursor keys” terminalele trimit `ESC O A`/`B`/`C`/`D`/`H`/`F`. Codul inserează `O` apoi litera ca text. `readEscapeSequence` din `reader.go` tratează deja `O` corect.
- Scenariu: o aplicație anterioară a lăsat terminalul în DECCKM; săgeata sus inserează `OA` în prompt.
- Recomandare: tratează `O` ca în `readEscapeSequence` (consumă un octet suplimentar și produce cheia). **DONE.**

#### 14. LOW — Lipirea (paste) elimină tab-urile și tratează octeții de control ca taste

- Fișiere: `internal/console/lineedit_keys.go:254` (`readPasteKey` → `keyForByte` pentru orice octet ≠ ESC), `:78` (`readKey` pentru `b < 0x20` → `keyUnknown`).
- Defect: în paste, un `0x03` din text declanșează `keyCtrlC` → `ErrInterrupt` și întrerupe linia; tab (`0x09`) e eliminat tăcut.
- Recomandare: în mod paste inserează doar caractere imprimabile și tab; ignoră restul explicit. **DONE.**

#### 15. LOW — Erorile de citire în picker devin „cancel” tăcut

- Fișiere: `internal/console/picker.go:146-147` (`readPickFromSource`, `src.next` cu orice eroare), `:180-181` (`readPickCooked`).
- Defect: orice eroare de citire (nu doar EOF) e mapată la `ErrPickCancelled`, deci o eroare de I/O apare ca anulare fără mesaj. Documentat în doc-ul funcției, dar contrar regulii de erori explicite.
- Recomandare: păstrează `ErrPickCancelled` pentru EOF/ESC/Ctrl+C și returnează eroarea reală pentru restul. **DONE.**

### Conflicte spec/cod (semnalate, nereconciliate)

- C-1: `specs/telegram/telegram.md` [X] Streaming handler: „`OnSystem` and maintenance callbacks are no-ops”. Cod: `internal/telegram/handler.go:156-158` trimite fiecare `OnSystem` ca mesaj „⚡ …” (`sendNotice`). Decizia (spec sau cod) e a proprietarului.
- C-2: `specs/telegram/telegram.md` [X] Streaming handler: „messages split at 3500 characters”. Cod: `internal/telegram/handler.go:555-589` măsoară `len(text)` (octeți), nu caractere.
- C-3: `specs/telegram/telegram.md` [X] Polling: „transient network errors retry after a fixed 2 s”. Cod: `internal/telegram/telegram.go:436-453` și `:413-419` retrimit și pentru 429/5xx și respectă `Retry-After`. Codul e mai larg decât specul.

### Verificare fix-uri anterioare (auditul din `git show HEAD:audit.md`)

- Toate findings-urile console/telegram marcate DONE au fost verificate în sursă, cu excepția celor de mai jos.
- #28 (F_SETFL per octet): incomplet, vezi finding 12.
- #9 (race flush Telegram), #10 (buffer lineedit sub `e.mu`), #7 (sudo în grup), #30 (`RequestSecret` explicit), #32 (UTF-8 la trunchiere în `splitTelegramText`), #33 (cap de body), #34 (drain cu limită): verificate, păstrate.
- Regresie: nicio regresie identificată față de fix-urile anterioare.

### Teste: lacune

- Nicio acoperire pentru suprapunerea watcher ESC / prompt sudo (finding 1).
- Niciun test pentru mesaje Telegram de peste 4096 caractere sau pentru oprirea fatală cu tură activă (findings 2, 3). În `telegram_test.go:536` există doar cap pe corpul de eroare.
- Niciun test cu `bridge.json` 0644 fără `sudo_password` (finding 6): toate testele scriu 0600 (`config_test.go`, `context_test.go:53`).
- Niciun test de race pentru shortcut concurent cu ticker-ul de lane (finding 4). `jobs_test.go` și `lineedit_test.go` referă `RefreshLane` fără concurență.
- Testele de ESC sunt pe `escDetector` (`turn_input_test.go`), nu pe watcher-ul real.
- Inventar: testele nu au fost citite integral; doar prezența și numele lor au fost verificate prin grep.

### Neverificate

- Finding 1: pierderea tastelor nu e reprodusă pe un terminal real (pty). Concluzia vine din citirea surselor (două citiri concurente pe același terminal). Se presupune stdin = terminal, cazul normal.
- Finding 2: limita de 4096 caractere a `sendMessage`/`editMessageText` vine din documentația Bot API (extern), nu din repo. Lanțul de fatal e verificat în sursă, dar nu e rulat.
- Finding 4 și 5: „race” e demonstrabil doar cu `go test -race` sau cu scenariu real; nu s-a rulat.
- Finding 13: comportamentul depinde de modul DECCKM al terminalului utilizatorului.
- Finding 11: nu s-a verificat dacă `GetSize` poate eșua în timpul unui `ReadLine` real.
- `internal/tools` (`ParseToolResult`, `ValidateSudoPassword`), `internal/runtime` (`RequestSudoApproval` apelat din turn, `deliverJobNotices`) și `internal/connect` au fost citite doar punctual, în afara scopului.

### Fișiere citite

Non-test, integral:
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/console/console.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/console/lineedit.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/console/lineedit_keys.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/console/lineedit_unix.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/console/reader.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/console/reader_input_unix.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/console/turn_input.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/console/turn_input_unix.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/console/turn_output_linux.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/console/turn_output_unix_other.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/console/jobs.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/console/picker.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/console/width.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/console/columns.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/console/doc.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/telegram/telegram.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/telegram/handler.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/telegram/commands.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/telegram/state.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/telegram/config.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/telegram/images.go`

Specs and docs:
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/specs/specs.md` (grep: console, telegram)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/specs/console/console.md` (integral)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/specs/telegram/telegram.md` (integral)
- `git show HEAD:audit.md` (prior audit, relevant items)

Tests (grep only, not read in full): `internal/console/*_test.go`, `internal/telegram/*_test.go`.

## 5. Audit BlazeAI — scope 5 (prompt, skills, platform, update, images, buildinfo, root, prompts, skills, assets, scripts, CI)


- Data: 2026-12-21
- Repo: `/mnt/DATA/Work/AI/PROJECTS/BlazeAI`, HEAD `19c5f3a`
- Mod: read-only. Nicio modificare în repo, niciun commit, niciun build în repo.
- Dimensiuni: corectitudine, securitate, concurență, erori/fallback-uri interzise, resurse, goluri de teste, conformitate cu `specs/` `[X]`.
- Total: **0 CRITICAL, 0 HIGH, 6 MEDIUM, 9 LOW**.
- Auditul anterior (`git show HEAD:audit.md`): verificat punctele din scope. Fixate și confirmate în sursă: #11 (semnătură checksums), #12 (cap citiri prompt), #14 (cap descărcare/extracție), #15 (cap pixeli înainte de decode), #34 (0700), #35 (lungime nume proiect), #39 (coliziuni proiect), #40 (validare ELF update), #41 (symlink prompt/skill), #42 (skew throttle), #43 (buffer first-run), #46 (validare nume skill). Nicio regresie confirmată la acestea. Unde doc-ul s-a schimbat fără cod (sau invers), e raportat mai jos ca finding nou, nu ca regresie a fix-ului.

### Verificări automate (toate PASS)

Rulate în ordinea din `.github/workflows/ci.yml`, go din `go.mod`, log-uri în `/tmp/claude-1000/s/056796335232/scratchpad/audit/`.

1. `gofmt -l .` — PASS, fără ieșire.
2. `go vet ./...` — PASS, rc=0, fără ieșire.
3. `go test -race ./...` — PASS, rc=0, 22 pachete `ok`, fără `FAIL`.
4. `go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...` — PASS, rc=0, fără ieșire.
5. `go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...` — PASS, rc=0, „No vulnerabilities found."
6. `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o /dev/null .` — PASS, rc=0, fără ieșire.

### CRITICAL

Niciunul.

### HIGH

Niciunul.

### MEDIUM

#### M1. Scriere în căi `/tmp` previzibile, fără `mktemp`; clobber prin symlink — `deploy_nas.sh:10`, `:13`, `:15-16`, `:68`
- Defect: scriptul folosește `/tmp/blazeai-bin` și `/tmp/blazeai_deploy/install.sh` cu nume fixe. `mkdir -p /tmp/blazeai_deploy` acceptă un director deja existent, iar `cat > .../install.sh` urmează symlink-uri.
- Scenariu: pe o mașină cu mai mulți useri, un alt user creează `/tmp/blazeai_deploy/install.sh -> ~/.bashrc` (sau `/tmp/blazeai-bin` ca symlink). La rularea deploy-ului, `cat >` suprascrie fișierul țintă cu scriptul de instalare. Alternativ, un atacator înlocuiește `install.sh` între scriere și `scp`, iar scriptul trimis pe NAS/nodul este controlat de el.
- Recomandare: `mktemp -d` pentru directorul de lucru și `mktemp` pentru binar; curățare cu `trap` pe EXIT; fără directoare fixe în `/tmp`. **DONE.**

#### M2. `Bootstrap` șterge `~/blazeai/sessions/` fără backup și conține detecție de stare legacy — `internal/platform/platform.go:211-217` (comentariu `:193-198`); spec `specs/platform/config.md:12`
- Defect: la fiecare pornire (inclusiv `exec` și daemoni), `os.RemoveAll` șterge `app_home/sessions/` dacă există. Nu există backup. `CLAUDE.md` (proiect, `Project Status: development`) cere: „no migrations, legacy detection, adapters, or fallbacks" și, pentru transformări de date, „backup first". Spec `[X]` documentează comportamentul, deci conflictul este între regula de proiect și spec/cod.
- Scenariu: utilizatorul are în `~/blazeai/sessions/` date păstrate de o versiune veche (sau un director cu același nume creat manual); prima pornire a noii versiuni le șterge definitiv, fără copie de siguranță și fără mesaj.
- Recomandare: de decis de Main. Opțiuni: (a) scoaterea curățării legacy din `Bootstrap` (regula de development), sau (b) backup în `backups/` înainte de ștergere și înregistrarea deciziei în spec. Conflictul este raportat, nu reconciliat. **DONE.**

#### M3. Cod generează etichete și marcaje BEGIN/END, contrar specului `[X]` — `internal/prompt/prompt.go:410-415` (`wrapDataBlock`), `:356` (`[SKILLS]`), `:283-284` (`[SKILL COMPATIBILITY DIAGNOSTICS]`); comentarii `prompt.go:4`, `:70`, `:419`
- Defect: `wrapDataBlock` emite `--- BEGIN DATA: <label> ---` și `--- END DATA: <label> ---` în jurul `USER INFO`, `USER RULES`, `PROJECT DIRECTIVES`. `buildWorkerSkillsSection` scrie heading-ul `[SKILLS]` în Go. Specul `specs/prompts/prompts.md:14` spune: „Builder values carry no generated labels or BEGIN/END markers" și „templates own headings". `prompts/readme.md:33-34` spune același lucru. Comentariile din cod spun „templates own headings", deci codul contrazice propria documentație.
- Scenariu: schimbarea formatului de delimitare sau a titlului de secțiune necesită modificarea Go, nu a template-ului; specul și codul divergă și nimeni nu observă, pentru că testele (`prompt_test.go`) verifică textul generat de cod, nu regula din spec. Cost în tokeni: marcaje redundante la fiecare apel LLM.
- Recomandare: de decis de Main. Opțiuni: (a) mutarea heading-urilor și a delimitatorilor în `prompts/sysprompt.md`, `prompts/worker.md`, cu `wrapDataBlock` eliminat; sau (b) actualizarea specului și a `prompts/readme.md` pentru a documenta markerele ca excepție. Conflictul este raportat, nu reconciliat. **DONE.**

#### M4. Timeout total de 30 s aplicat și descărcării asset-ului de update — `internal/update/update.go:164` (`client()`), `:517-540` (`downloadToFile`), `:45` (`maxAssetBytes` 100 MB)
- Defect: `http.Client{Timeout: 30 * time.Second}` limitează durata totală a requestului, inclusiv citirea corpului. Asset-ul poate avea până la 100 MB (`:45`); `downloadToFile` îl citește integral pe același client.
- Scenariu: pe o conexiune lentă, un asset de câțiva zeci de MB nu se termină în 30 s; `install` întoarce `download asset: ... Client.Timeout exceeded`, update-ul eșuează la fiecare verificare (throttle 24 h), iar utilizatorul rămâne pe versiunea veche cu un aviz de eroare. Dimensiunea reală a asset-ului și viteza conexiunii nu sunt măsurate (vezi Neverificate).
- Recomandare: timeout pe conexiune/header (de ex. `Transport` cu `ResponseHeaderTimeout`) sau context cu deadline doar pentru request-urile de metadate (`releases/latest`, `checksums.txt`), fără timeout total pe descărcarea asset-ului; păstrarea capului de 100 MB. **DONE.**

#### M5. Installerul de deploy seminează un catalog embedded `{"adapters":{}}` — `deploy_nas.sh:14`, `:63`
- Defect: dacă `~/blazeai/config/model_adapters.json` lipsește, installerul scrie un catalog gol embedded. `CLAUDE.md` (proiect) spune că excepția pentru catalog nu autorizează „an embedded backup catalog", iar la lipsa unui catalog valid aplicația trebuie să pornească fără catalog, nu cu un catalog de rezervă.
- Scenariu: pe un NAS nou, catalogul seminat intră în locul stării „fără catalog local" și poate fi tratat ca un catalog local (efectul exact în validarea config nu este verificat, vezi Neverificate). Modelele din catalog apar ca inexistente, în loc de eroarea „catalog unavailable".
- Recomandare: de decis de Main. Eliminarea seminării (installerul nu scrie `model_adapters.json`; sincronizarea creează fișierul) sau documentarea excepției în `CLAUDE.md`. **DONE.**

#### M6. Installerul embedded din `deploy_nas.sh` înlocuiește binarul non-atomic și fără verificare ELF, duplicând `scripts/install.sh` — `deploy_nas.sh:31-32` (doar `-s`), `:35-36` (`rm -f` apoi `cp`)
- Defect: `rm -f -- "$target_bin"` și `cp -- "$temp_bin" "$target_bin"` lasă o fereastră în care `~/.local/bin/blazeai` lipsește sau este parțial scris. Verificarea intrării binare este doar `-s` (non-goală), nu magic ELF; `scripts/install.sh:34` are verificare ELF. Procedura de Deploy din `CLAUDE.md` cere copiere în nume temporar și `mv` atomic.
- Scenariu: un tick de daemon sau un `exec` pornit în timpul `cp` execută un binar trunchiat și eșuează cu „exec format error"; un base64 corupt care produce un fișier non-goală trece verificarea și înlocuiește binarul funcțional cu gunoi.
- Recomandare: în installerul embedded, `cp` în nume temporar din același director, verificare magic ELF și `mv -fT`, ca în `scripts/install.sh:118-123`; sau reutilizarea directă a `scripts/install.sh` în loc de duplicarea logicii.

### LOW **DONE.**

#### L1. Import duplicat `image/jpeg` — `internal/images/images.go:15-16`
- Defect: `"image/jpeg"` și `_ "image/jpeg"` în același fișier. Compilează, dar e redundant.
- Recomandare: păstrarea unui singur import; `jpeg.Encode` rămâne folosit. **DONE.**

#### L2. Vârf de memorie mare pentru imagini până la limita de 50 M pixeli — `internal/images/images.go:47-64`, `:73-74`
- Defect: limita de pixeli (`:25`) permite o imagine decodată de ~200 MB (RGBA, 4 B/px). Pentru PNG cu alpha, `:60` alocă o a doua copie RGBA de aceeași dimensiune pentru aplatizare. Vârf estimat ~400 MB+ per apel, neprobat.
- Scenariu: un PNG 50 M px cu alpha, citit prin `read_file`, pe un NAS cu RAM mic, poate duce procesul la OOM. Estimare din layout-ul pixelilor Go; nu a fost măsurată.
- Recomandare: dacă e confirmat la măsurare, scăderea limitei de pixeli sau aplatizarea direct în destinația redimensionată, fără copie completă. **DONE.**

#### L3. Fișiere temporare cu imagini nu sunt șterse — `assets/mcp_client.py:130-134`
- Defect: `content_text` scrie fiecare imagine cu `tempfile.mkstemp` (0600) și nu o șterge niciodată. Fiecare apel `client.py call` cu imagine lasă un fișier în `/tmp`.
- Scenariu: un skill MCP care returnează imagini repetat umple `/tmp` și păstrează conținutul (potențial sensibil) după terminarea sesiunii.
- Recomandare: fișierele să fie create într-un director de sesiune sau șterse după ce calea a fost afișată și consumată; de confirmat cu Main dacă LLM-ul citește fișierul după ieșirea scriptului. **DONE.**

#### L4. Comentariul de pachet din `skills.go` contrazice `Resolve` — `internal/skills/skills.go:7` vs `:206-231`
- Defect: header-ul spune „ambiguous names error". `Resolve` alege primul match (builtin → global → project), fără eroare de ambiguitate. Specul `specs/prompts/skills.md:18` și regula din `CLAUDE.md` confirmă comportamentul din cod.
- Recomandare: corectarea header-ului (doar documentație). **DONE.**

#### L5. `prompts/readme.md` depășit față de cod — `prompts/readme.md:86`, `:88-89` vs `internal/prompt/prompt.go:67-68`, `:96-105`
- Defect 1: `readme.md:86` spune că `{SESSION_DIR}` se citește „live at render time". Codul face snapshot o dată per build (`prompt.go:67`, `sessionFolderValue` la `:96-105`).
- Defect 2: `readme.md:88-89` cere „the selected `sysprompt.{os}.md`". Nu există astfel de fișiere; `prompt.go:443` folosește `sysprompt.md`.
- Recomandare: actualizarea `prompts/readme.md` (doc only). **DONE.**

#### L6. Logică de citire a unei linii duplicată — `firstrun.go:34-41` și `:51-57`
- Defect: `ReadLine` și `readLine` din `Choose` au aceeași logică (`ReadString('\n')`, `TrimSpace`, tratarea EOF). Nu e un bug, dar e duplicare evitabilă.
- Recomandare: `Choose` să apeleze `f.ReadLine("")` sau un helper comun; fără abstracție nouă. **DONE.**

#### L7. Citire nelimitată a corpului de răspuns la erori și redirect-uri — `internal/update/update.go:260`, `:263`, `:528`, `:574`
- Defect: `io.Copy(io.Discard, resp.Body)` fără `LimitReader` pe căile de eroare și pe răspunsul de succes al `releases/latest`. Limitată doar de timeout-ul de 30 s (`:164`).
- Scenariu: un server care trimite corp mare pe o eroare consumă bandă și CPU până la expirarea timeout-ului.
- Recomandare: `io.CopyN` sau `io.LimitReader` cu cap mic (de ex. 64 KB), consistent cu `downloadBytes`. **DONE.**

#### L8. Verificarea cheii de semnare se face după build-ul complet — `scripts/release.sh:61-74` (build), `:80-84` (verificare cheie)
- Defect: lipsa `BLAZEAI_RELEASE_KEY` se detectează abia după compilarea și împachetarea tuturor țintelor.
- Scenariu: un release cu cheie lipsă pierde minute de build până la eroare; nu corupe nimic (`dist/` nu e creat până la `mv`).
- Recomandare: mutarea verificării la începutul scriptului, lângă celelalte verificări de mediu. **DONE.**

#### L9. Citire cu `Lstat` urmată de `Open` (TOCTOU) — `internal/skills/skills.go:246` și `:253`; `internal/prompt/prompt.go:228-239`
- Defect: între verificarea „regular file" și deschidere, fișierul poate fi înlocuit cu un symlink. Verificarea nu e atomică.
- Scenariu: necesită scriere locală în `app_home` sau în directorul de proiect de către un alt proces; impact: citirea unui fișier din afara directorului intenționat. Gravitate mică în modelul de amenințare al unui single-user.
- Recomandare: `os.Open` urmat de `f.Stat()` (verificare pe descriptor), fără `Lstat` separat. De aplicat doar dacă Main consideră relevant modelul de amenințare. **DONE.**

### Neverificate

- `assets/mcp_client.py:17`: pachetul `httpx2` și API-ul `httpx2.AsyncClient`/`Timeout` nu au fost verificate; nu există mediu Python cu `mcp`/`httpx2` în repo.
- `.github/workflows/ci.yml:18`, `:20`: existența și versiunile `actions/checkout@v7`, `actions/setup-go@v7` nu au fost verificate (fără acces la registrul de acțiuni).
- M5: efectul exact al lui `{"adapters":{}}` asupra validării configurației nu a fost urmărit în `internal/config/` (scope-ul meu nu include config); rămâne ca descriere a conflictului cu regula.
- M4: dimensiunea reală a asset-ului de release și viteza rețelei nu sunt măsurate; severitatea depinde de ele.
- L2: vârful de memorie este estimat din layout-ul pixelilor, neprobat.
- `internal/runtime/update_check.go:24-29` (`runUpdateCheck`): `a.Handler.OnSystem` este apelat din goroutine-ul de update, în paralel cu consola; respectarea contractului „single-goroutine" depinde de implementarea `Handler` (runtime, în afara scope-ului). Nu a fost verificat.
- `scripts/install.sh`, `scripts/release.sh`, `deploy_nas.sh`: nu există teste automate; nu au fost rulate (doar citite). Comportamentul la erori de rețea sau la `$HOME` nestandard nu a fost testat.
- `internal/prompt/prompt.go:89-90` (race documentat cu `AutoName`): declarat de autor, în afara verificării mele; nu l-am reevaluat.
- Specurile `specs/prompts/*.md`, `specs/platform/*.md`, `specs/runtime/auto-update.md`, `specs/runtime/worker.md` au fost citite prin excerpte (grep), nu integral.
- Skim teste: `prompt_test.go` (55 funcții), `skills_test.go`, `platform_test.go`, `images_test.go`, `update_test.go` (32 funcții) — acoperă cazurile de limită și symlink-urile din cod. Lipsesc: teste pentru `scripts/*.sh` și `assets/mcp_client.py`; test pentru `ResizeToJPEG` cu memorie (vezi L2); test pentru ordinea `[SKILLS]`/diagnostice în worker (doar `TestBuildRuntimePartWorkerSkills`).

### Fișiere citite

- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/CLAUDE.md` (proiect, încărcat în context) și regulile globale ale utilizatorului
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/prompt/prompt.go` (integral), `doc.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/skills/skills.go` (integral), `doc.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/platform/platform.go` (integral), `doc.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/update/update.go` (integral)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/images/images.go` (integral), `doc.go`
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/internal/buildinfo/buildinfo.go` (integral)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/main.go` (integral), `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/firstrun.go` (integral), `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/embed.go` (integral)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/prompts/sysprompt.md`, `worker.md`, `compaction.main.md`, `compaction.oversized.md`, `readme.md`, `transport.console.md`, `transport.telegram.md`, `transport.daemon.md` (integral); `prompts/tools/*.md` și `skills/*.md`: doar listare de dimensiuni și grep de placeholdere
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/assets/mcp_client.py` (integral)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/scripts/install.sh`, `scripts/release.sh`, `scripts/release-sign/main.go` (integral)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/deploy_nas.sh` (integral)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/.github/workflows/ci.yml` (integral)
- `/mnt/DATA/Work/AI/PROJECTS/BlazeAI/specs/specs.md` (index, grep), `specs/prompts/prompts.md`, `specs/prompts/skills.md`, `specs/platform/config.md`, `specs/runtime/auto-update.md`, `specs/runtime/worker.md` (excerpte)
- `internal/config/model_catalog.go` (grep), `internal/runtime/update_check.go` (integral, pentru apelul de update), `internal/compaction/compaction.go:240-247` (grep pentru placeholdere)
- Teste: nume de funcții din `prompt_test.go`, `skills_test.go`, `platform_test.go`, `images_test.go`, `buildinfo_test.go`, `update_test.go`
- `git show HEAD:audit.md` (auditul anterior, grep pe fișierele din scope)

