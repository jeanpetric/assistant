---
name: PR ready to merge
description: Once PR is ready to merge, do validation checks before it's actually merged
model:
artifact: false
---

ovaj PR je ready to merge. zelim napraviti zadnju verfikaciju prije toga:
- da li je sigurno mergati bez paznje na poredak ostalih PR-ova iz parent taska?
- da li su svi konflikti rjeseni?
- da li postoje neke rupe u PR-u u smislu zahtjeva za quality koji botovi obicno provjeravaju i sta bi moglo kasnije utjecati na revert ovog PR-a?

## Review protiv propusta koje su revieweri već našli
Pročitaj cijeli diff. Za svaku točku traži konkretan primjer u diffu i provjeri ga u kodu (grep, čitanje fileova), ne nagađaj.

### Za svaki PR, u svakom repou
1. **Ponovna upotreba:** Postoji li u repou već nova konstanta, helper ili komponenta?
2. **Imena:** Govori li ime istinu u svim slučajevima?
3. **Paritet putanja:** Rade li sve sestrinske putanje koje PR dira ili opis spominje isto?
4. **Promjena ponašanja prema baseu:** Što korisnik dobije na baseu, a s ovim PR-om više ne dobije?
5. **Testovi:** test prolazi kroz stvarnu grešku, a ne zove handler direktno; nema duplog testa na drugoj razini; nema komentara koji prepričavaju kod.
6. **Opis PR-a prema diffu:** Je li svaka tvrdnja iz opisa istinita u diffu?
7. **Neistestirani scenariji:** Što nije pokriveno: druga uloga, odustajanje pa ponovni pokušaj, drugi tip entiteta, promjena s druge strane?

### Lekcije repoa
Za svaki repo koji PR dira (ime iz `origin`, npr. `productiveio/frontend` → `frontend`) pročitaj `~/.claude/review-lessons/<repo>.md` ako postoji i prođi i njegove točke, uz izvore koje navodi. Ako ne postoji, ovaj dio preskoči.

Za svaki nalaz napiši file:line, što je problem i prijedlog.

na poslijetku mi napisi svoj zakljucak (verdict), da li bis isao:
- odmah u merge
- popravio jos neke sitnice
- proci jos jednom detaljnije PR i popraviti vise stvari

## Kao korak workflowa
Kad je ova sesija korak workflowa, javi zaključak s `report_step`:
- **pass**: "odmah u merge"; summary je zaključak u jednoj rečenici.
- **needs_you**: "popravio još neke sitnice" ili "proći još jednom detaljnije"; summary je zaključak, a findings svi nalazi (file:line, problem, prijedlog), da odlučim ja.
