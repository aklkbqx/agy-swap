package hud

import (
	"encoding/binary"
	"sort"
)

func encodeCompiledSwapIndex(idx *compiledSwapIndex) []byte {
	buf := make([]byte, 0, 1024)
	buf = append(buf, swapCacheMagic...)
	buf = binary.LittleEndian.AppendUint16(buf, swapCacheVersion)
	buf = appendBinString(buf, idx.SwapDir)
	buf = appendFileSig(buf, idx.CfgSig)
	buf = appendFileSig(buf, idx.AccSig)
	buf = appendFileSig(buf, idx.QuotaCacheSig)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(int32(idx.MinRemainingPct)))

	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(idx.AliasByEmail)))
	if len(idx.AliasByEmail) > 0 {
		akeys := make([]string, 0, len(idx.AliasByEmail))
		for k := range idx.AliasByEmail {
			akeys = append(akeys, k)
		}
		sort.Strings(akeys)
		for _, k := range akeys {
			buf = appendBinString(buf, k)
			buf = appendBinString(buf, idx.AliasByEmail[k])
		}
	}

	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(idx.Accounts)))
	for i := range idx.Accounts {
		buf = appendCompiledAccount(buf, &idx.Accounts[i])
	}
	return buf
}

func appendCompiledAccount(buf []byte, a *compiledSwapAccount) []byte {
	buf = appendBinString(buf, a.Email)
	buf = appendBinString(buf, a.EmailLower)
	buf = appendBinString(buf, a.Alias)
	buf = appendBinString(buf, a.Tier)
	buf = appendBoolByte(buf, a.HasSecret)
	buf = appendBoolByte(buf, a.Ineligible)
	buf = appendBoolByte(buf, a.HasObserved)
	buf = binary.LittleEndian.AppendUint64(buf, uint64(a.ObservedUnixNano))

	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(a.Cooldowns)))
	for _, cd := range a.Cooldowns {
		buf = appendBinString(buf, cd.Family)
		buf = binary.LittleEndian.AppendUint64(buf, uint64(cd.ResetUnixNano))
	}

	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(a.Buckets)))
	for _, bk := range a.Buckets {
		buf = appendBinString(buf, bk.ID)
		buf = binary.LittleEndian.AppendUint64(buf, mathFloat64Bits(bk.RemainingFraction))
		buf = appendBoolByte(buf, bk.HasReset)
		buf = binary.LittleEndian.AppendUint64(buf, uint64(bk.ResetUnixNano))
	}
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(a.AvailableModels)))
	for _, m := range a.AvailableModels {
		buf = appendBinString(buf, m)
	}
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(a.DisabledModels)))
	for _, m := range a.DisabledModels {
		buf = appendBinString(buf, m)
	}
	return buf
}

func decodeCompiledSwapIndex(raw []byte) (*compiledSwapIndex, bool) {
	if len(raw) < 6 || string(raw[:4]) != swapCacheMagic {
		return nil, false
	}
	if binary.LittleEndian.Uint16(raw[4:6]) != swapCacheVersion {
		return nil, false
	}
	r := binReader{b: raw, pos: 6}

	swapDir, ok := r.readString()
	if !ok {
		return nil, false
	}
	cfgSig, ok := r.readFileSig()
	if !ok {
		return nil, false
	}
	accSig, ok := r.readFileSig()
	if !ok {
		return nil, false
	}
	qcSig, ok := r.readFileSig()
	if !ok {
		return nil, false
	}
	minPctU, ok := r.readUint32()
	if !ok {
		return nil, false
	}

	aliasByEmail, ok := decodeStringMap(&r)
	if !ok {
		return nil, false
	}
	accCount, ok := r.readUint32()
	if !ok || accCount > 4096 {
		return nil, false
	}
	accounts := make([]compiledSwapAccount, 0, accCount)
	for i := uint32(0); i < accCount; i++ {
		acc, ok := decodeCompiledAccount(&r)
		if !ok {
			return nil, false
		}
		accounts = append(accounts, acc)
	}
	if r.pos != len(r.b) {
		return nil, false
	}

	return &compiledSwapIndex{
		SwapDir:         swapDir,
		CfgSig:          cfgSig,
		AccSig:          accSig,
		QuotaCacheSig:   qcSig,
		MinRemainingPct: int(int32(minPctU)),
		AliasByEmail:    aliasByEmail,
		Accounts:        accounts,
	}, true
}

func decodeStringMap(r *binReader) (map[string]string, bool) {
	n, ok := r.readUint32()
	if !ok || n > 4096 {
		return nil, false
	}
	if n == 0 {
		return nil, true
	}
	out := make(map[string]string, n)
	for i := uint32(0); i < n; i++ {
		k, ok1 := r.readString()
		v, ok2 := r.readString()
		if !ok1 || !ok2 {
			return nil, false
		}
		out[k] = v
	}
	return out, true
}

func decodeCompiledAccount(r *binReader) (compiledSwapAccount, bool) {
	var a compiledSwapAccount
	var ok bool
	if a.Email, ok = r.readString(); !ok {
		return a, false
	}
	if a.EmailLower, ok = r.readString(); !ok {
		return a, false
	}
	if a.Alias, ok = r.readString(); !ok {
		return a, false
	}
	if a.Tier, ok = r.readString(); !ok {
		return a, false
	}
	if a.HasSecret, ok = r.readBool(); !ok {
		return a, false
	}
	if a.Ineligible, ok = r.readBool(); !ok {
		return a, false
	}
	if a.HasObserved, ok = r.readBool(); !ok {
		return a, false
	}
	obsU, ok := r.readUint64()
	if !ok {
		return a, false
	}
	a.ObservedUnixNano = int64(obsU)

	cdCount, ok := r.readUint32()
	if !ok || cdCount > 4096 {
		return a, false
	}
	if cdCount > 0 {
		a.Cooldowns = make([]compiledCooldown, 0, cdCount)
		for j := uint32(0); j < cdCount; j++ {
			fam, ok1 := r.readString()
			rstU, ok2 := r.readUint64()
			if !ok1 || !ok2 {
				return a, false
			}
			a.Cooldowns = append(a.Cooldowns, compiledCooldown{
				Family:        fam,
				ResetUnixNano: int64(rstU),
			})
		}
	}

	bkCount, ok := r.readUint32()
	if !ok || bkCount > 4096 {
		return a, false
	}
	if bkCount > 0 {
		a.Buckets = make([]compiledBucket, 0, bkCount)
		for j := uint32(0); j < bkCount; j++ {
			id, ok1 := r.readString()
			fracBits, ok2 := r.readUint64()
			hasReset, ok3 := r.readBool()
			rstU, ok4 := r.readUint64()
			if !ok1 || !ok2 || !ok3 || !ok4 {
				return a, false
			}
			a.Buckets = append(a.Buckets, compiledBucket{
				ID:                id,
				RemainingFraction: mathFloat64FromBits(fracBits),
				HasReset:          hasReset,
				ResetUnixNano:     int64(rstU),
			})
		}
	}
	availCount, ok := r.readUint32()
	if !ok || availCount > maxSwapCacheModels {
		return a, false
	}
	if availCount > 0 {
		a.AvailableModels = make([]string, 0, availCount)
		for j := uint32(0); j < availCount; j++ {
			m, ok1 := r.readString()
			if !ok1 {
				return a, false
			}
			a.AvailableModels = append(a.AvailableModels, m)
		}
	}
	disCount, ok := r.readUint32()
	if !ok || disCount > maxSwapCacheModels {
		return a, false
	}
	if disCount > 0 {
		a.DisabledModels = make([]string, 0, disCount)
		for j := uint32(0); j < disCount; j++ {
			m, ok1 := r.readString()
			if !ok1 {
				return a, false
			}
			a.DisabledModels = append(a.DisabledModels, m)
		}
	}
	return a, true
}

func appendBoolByte(dst []byte, v bool) []byte {
	if v {
		return append(dst, 1)
	}
	return append(dst, 0)
}

func appendBinString(dst []byte, s string) []byte {
	dst = binary.LittleEndian.AppendUint32(dst, uint32(len(s)))
	return append(dst, s...)
}

func appendFileSig(dst []byte, sig fileStatSig) []byte {
	dst = appendBoolByte(dst, sig.Exists)
	dst = binary.LittleEndian.AppendUint64(dst, uint64(sig.ModNano))
	return binary.LittleEndian.AppendUint64(dst, uint64(sig.Size))
}

type binReader struct {
	b   []byte
	pos int
}

func (r *binReader) readBool() (bool, bool) {
	if r.pos >= len(r.b) {
		return false, false
	}
	v := r.b[r.pos] != 0
	r.pos++
	return v, true
}

func (r *binReader) readUint32() (uint32, bool) {
	if r.pos+4 > len(r.b) {
		return 0, false
	}
	v := binary.LittleEndian.Uint32(r.b[r.pos : r.pos+4])
	r.pos += 4
	return v, true
}

func (r *binReader) readUint64() (uint64, bool) {
	if r.pos+8 > len(r.b) {
		return 0, false
	}
	v := binary.LittleEndian.Uint64(r.b[r.pos : r.pos+8])
	r.pos += 8
	return v, true
}

func (r *binReader) readString() (string, bool) {
	n, ok := r.readUint32()
	if !ok || n > maxSwapCacheStr || r.pos+int(n) > len(r.b) {
		return "", false
	}
	s := string(r.b[r.pos : r.pos+int(n)])
	r.pos += int(n)
	return s, true
}

func (r *binReader) readFileSig() (fileStatSig, bool) {
	ex, ok1 := r.readBool()
	mod, ok2 := r.readUint64()
	sz, ok3 := r.readUint64()
	if !ok1 || !ok2 || !ok3 {
		return fileStatSig{}, false
	}
	return fileStatSig{Exists: ex, ModNano: int64(mod), Size: int64(sz)}, true
}
