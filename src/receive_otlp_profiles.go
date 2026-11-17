package unidash

// receive_otlp_profiles.go: OpenTelemetry profiles, as OTLP 1.8's profiles v1development protocol has them:
// ExportProfilesServiceRequest over HTTP (POST /v1development/profiles and /v1/profiles, protobuf or JSON) and gRPC
// (ProfilesService/Export), on the otlp receiver and the main port. Each Profile becomes a pprof of its one sample
// type, one per service.name its samples carry; the resource's, scope's and profile's attributes are its labels.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
)

// The parts of an ExportProfilesServiceRequest UniDash reads, as protojson spells them.
type (
	otlpProfReq struct {
		ResourceProfiles []otlpProfResource `json:"resourceProfiles"`
		Dictionary       otlpProfDict       `json:"dictionary"`
	}
	otlpProfResource struct {
		Resource      rcvOTLPAttrs    `json:"resource"`
		ScopeProfiles []otlpProfScope `json:"scopeProfiles"`
	}
	otlpProfScope struct {
		Scope struct {
			Attributes []rcvKV `json:"attributes"`
		} `json:"scope"`
		Profiles []otlpProfile `json:"profiles"`
	}
	otlpProfile struct {
		SampleType      otlpProfType     `json:"sampleType"`
		Samples         []otlpProfSample `json:"samples"`
		TimeUnixNano    rcvU64           `json:"timeUnixNano"`
		DurationNano    rcvU64           `json:"durationNano"`
		PeriodType      otlpProfType     `json:"periodType"`
		Period          profI64          `json:"period"`
		OriginalFormat  string           `json:"originalPayloadFormat"`
		OriginalPayload []byte           `json:"originalPayload"`
		Attributes      []int32          `json:"attributeIndices"`
	}
	otlpProfType struct {
		Type int32 `json:"typeStrindex"`
		Unit int32 `json:"unitStrindex"`
	}
	otlpProfSample struct {
		Stack      int32     `json:"stackIndex"`
		Values     []profI64 `json:"values"`
		Attributes []int32   `json:"attributeIndices"`
		Timestamps []rcvU64  `json:"timestampsUnixNano"`
	}
	otlpProfDict struct {
		Mappings   []otlpProfMapping  `json:"mappingTable"`
		Locations  []otlpProfLocation `json:"locationTable"`
		Functions  []otlpProfFunction `json:"functionTable"`
		Strings    []string           `json:"stringTable"`
		Attributes []otlpProfAttr     `json:"attributeTable"`
		Stacks     []otlpProfStack    `json:"stackTable"`
	}
	otlpProfMapping struct {
		Start  rcvU64 `json:"memoryStart"`
		Limit  rcvU64 `json:"memoryLimit"`
		Offset rcvU64 `json:"fileOffset"`
		File   int32  `json:"filenameStrindex"`
	}
	otlpProfLocation struct {
		Mapping int32          `json:"mappingIndex"`
		Address rcvU64         `json:"address"`
		Lines   []otlpProfLine `json:"lines"`
	}
	otlpProfLine struct {
		Function int32   `json:"functionIndex"`
		Line     profI64 `json:"line"`
		Column   profI64 `json:"column"`
	}
	otlpProfFunction struct {
		Name   int32   `json:"nameStrindex"`
		System int32   `json:"systemNameStrindex"`
		File   int32   `json:"filenameStrindex"`
		Start  profI64 `json:"startLine"`
	}
	otlpProfAttr struct {
		Key   int32  `json:"keyStrindex"`
		Value rcvAny `json:"value"`
		Unit  int32  `json:"unitStrindex"`
	}
	otlpProfStack struct {
		Locations []int32 `json:"locationIndices"`
	}
	profI64 int64 // protojson writes 64-bit numbers as strings
)

func (n *profI64) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil
	}
	v, err := strconv.ParseInt(strings.Trim(string(b), `"`), 10, 64)
	*n = profI64(v)
	return err
}

// otlpProfileRoutes adds OTLP profiles to the otlp receiver: push and grpc are rcvHandler's.
func otlpProfileRoutes(mux *http.ServeMux, out *rcvOut, push func(take func(w http.ResponseWriter, body []byte, ctype string) error) http.HandlerFunc,
	grpc func(call func(msg []byte) ([]byte, error)) http.HandlerFunc) {
	h := push(func(w http.ResponseWriter, body []byte, ctype string) error {
		proto := strings.Contains(ctype, "protobuf")
		ms, err := otlpProfiles(body, proto, pprofRcvBytes)
		if err == nil {
			out.profiles(ms)
			otlpReply(w, proto, nil)
		}
		return err
	})
	mux.HandleFunc("POST /v1development/profiles", h)
	mux.HandleFunc("POST /v1/profiles", h)
	mux.HandleFunc("POST /opentelemetry.proto.collector.profiles.v1development.ProfilesService/Export", grpc(func(msg []byte) ([]byte, error) {
		ms, err := otlpProfiles(msg, true, pprofRcvBytes)
		out.profiles(ms)
		return nil, err
	}))
}

// otlpProfiles decodes an ExportProfilesServiceRequest, protobuf or JSON, into profiles: one per Profile and
// service.name of its samples. A Profile carrying its original pprof (originalPayloadFormat "pprof") is that, which
// may unzip to at most limit bytes (pprofPush). Samples with the same stack and attributes are added up first, and
// each stack is walked once, so a sample costs about its own bytes; the pprofs built count against the push as they
// grow (a stack shared by many samples with different attributes is one copy per sample in a pprof).
func otlpProfiles(body []byte, proto bool, limit int) ([]profileMsg, error) {
	var req otlpProfReq
	var err error
	if proto {
		req, err = otlpProfProto(body)
	} else {
		err = rcvUnmarshal(body, &req)
	}
	if err != nil {
		return nil, fmt.Errorf("bad ExportProfilesServiceRequest: %v", err)
	}
	d := &req.Dictionary
	bad := false // an index out of range somewhere
	ok := func(i int32, n int) bool {
		if i < 0 || int(i) >= n {
			bad = true
			return false
		}
		return true
	}
	str := func(i int32) string {
		if !ok(i, len(d.Strings)) {
			return ""
		}
		return d.Strings[i]
	}
	addAttrs := func(labels map[string]string, attrs []rcvKV) {
		for _, kv := range attrs {
			if s, isStr := kv.Value.v.(string); isStr && okLabel(s) {
				labels[kv.Key] = s
			}
		}
	}
	var out []profileMsg
	q := newPprofPush(limit, len(body))
	for _, rp := range req.ResourceProfiles {
		for _, sp := range rp.ScopeProfiles {
			labels := map[string]string{}
			addAttrs(labels, rp.Resource.Attributes)
			addAttrs(labels, sp.Scope.Attributes)
			for i := range sp.Profiles {
				prof := &sp.Profiles[i]
				plabels := maps.Clone(labels)
				for _, ai := range prof.Attributes {
					if ok(ai, len(d.Attributes)) {
						if s, isStr := d.Attributes[ai].Value.v.(string); isStr && okLabel(s) {
							plabels[str(d.Attributes[ai].Key)] = s
						}
					}
				}
				delete(plabels, "")
				if prof.OriginalFormat == "pprof" && len(prof.OriginalPayload) > 0 {
					p, err := q.decode(prof.OriginalPayload)
					if err != nil {
						return nil, err
					}
					out = append(out, profileMsgOf(p, nil, plabels))
					continue
				}
				type built struct {
					b      *pprofBuilder
					locs   map[int32]uint64   // the dictionary's location → the builder's
					stacks map[int32][]uint64 // the dictionary's stack → the builder's locations
				}
				type summed struct { // samples with the same stack and attributes
					b      *pprofBuilder
					locs   []uint64
					labels []pprofLabel
					v      int64
				}
				byService := map[string]*built{}
				var services []string
				sums := map[string]*summed{} // by stack and attribute indexes
				var order []*summed
				var key []byte
				for _, s := range prof.Samples {
					v := int64(len(s.Timestamps)) // without values, each time it was seen counts one
					if len(s.Values) > 0 {
						v = 0
						for _, x := range s.Values {
							v += int64(x)
						}
					}
					key = binary.AppendVarint(key[:0], int64(s.Stack))
					for _, ai := range s.Attributes {
						key = binary.AppendVarint(key, int64(ai))
					}
					if sm := sums[string(key)]; sm != nil {
						sm.v += v
						continue
					}
					svc := ""
					var sl []rcvKV // the sample's attributes, but service.name
					var units []string
					for _, ai := range s.Attributes {
						if !ok(ai, len(d.Attributes)) {
							continue
						}
						a := d.Attributes[ai]
						if k := str(a.Key); k == "service.name" {
							svc, _ = a.Value.v.(string)
						} else if k != "" {
							sl = append(sl, rcvKV{Key: k, Value: a.Value})
							units = append(units, str(a.Unit))
						}
					}
					bt := byService[svc]
					if bt == nil {
						bt = &built{b: newPprofBuilder(true), locs: map[int32]uint64{}, stacks: map[int32][]uint64{}}
						bt.b.sampleType(str(prof.SampleType.Type), str(prof.SampleType.Unit))
						bt.b.p.periodType = pprofType{bt.b.str(str(prof.PeriodType.Type)), bt.b.str(str(prof.PeriodType.Unit))}
						bt.b.p.period, bt.b.p.timeNanos, bt.b.p.durationNanos = int64(prof.Period), int64(prof.TimeUnixNano), int64(prof.DurationNano)
						byService[svc] = bt
						services = append(services, svc)
					}
					b := bt.b
					if !ok(s.Stack, len(d.Stacks)) {
						continue
					}
					locs, walked := bt.stacks[s.Stack]
					if !walked {
						st := d.Stacks[s.Stack].Locations
						if len(st) > pprofMaxStack {
							return nil, fmt.Errorf("bad ExportProfilesServiceRequest: a stack of more than %d locations", pprofMaxStack)
						}
						for _, li := range st {
							id, seen := bt.locs[li]
							if !seen {
								if !ok(li, len(d.Locations)) {
									continue
								}
								loc := d.Locations[li]
								var m uint64
								if loc.Mapping > 0 && ok(loc.Mapping, len(d.Mappings)) { // index 0 is no mapping
									dm := d.Mappings[loc.Mapping]
									m = b.mapping(pprofMapping{start: uint64(dm.Start), limit: uint64(dm.Limit), offset: uint64(dm.Offset)}, str(dm.File), "")
								}
								var lines []pprofLine
								for _, ln := range loc.Lines {
									var f uint64
									if ok(ln.Function, len(d.Functions)) {
										df := d.Functions[ln.Function]
										f = b.function(str(df.Name), str(df.System), str(df.File), int64(df.Start))
									}
									lines = append(lines, pprofLine{f, int64(ln.Line), int64(ln.Column)})
								}
								id = b.location(m, uint64(loc.Address), lines, false)
								bt.locs[li] = id
							}
							locs = append(locs, id)
						}
						bt.stacks[s.Stack] = locs
					}
					var pl []pprofLabel
					for j, kv := range sl {
						l := pprofLabel{key: b.str(kv.Key), numUnit: b.str(units[j])}
						switch x := kv.Value.v.(type) {
						case int64:
							l.num = x
						default:
							l.str = b.str(text(x))
						}
						pl = append(pl, l)
					}
					if err := q.take(8 * (len(locs) + len(pl) + 1)); err != nil { // what it takes in memory, roughly
						return nil, err
					}
					sm := &summed{b, locs, pl, v}
					sums[string(key)] = sm
					order = append(order, sm)
				}
				for _, sm := range order {
					sm.b.sample(sm.locs, []int64{sm.v}, sm.labels)
				}
				for _, svc := range services {
					p := byService[svc].b.profile()
					if len(p.samples) == 0 {
						continue
					}
					l := plabels
					if svc != "" {
						l = maps.Clone(plabels)
						l["service.name"] = svc
					}
					out = append(out, profileMsgOf(p, nil, l))
				}
			}
		}
	}
	if bad {
		return nil, errors.New("bad ExportProfilesServiceRequest: an index out of its table")
	}
	return out, nil
}

// otlpProfProto decodes ExportProfilesServiceRequest{resource_profiles=1: ResourceProfiles{resource=1:
// Resource{attributes=1}, scope_profiles=2: ScopeProfiles{scope=1: {attributes=3}, profiles=2: Profile}},
// dictionary=2: ProfilesDictionary}.
func otlpProfProto(b []byte) (req otlpProfReq, err error) {
	err = rcvPB(b, func(num int, _ uint64, b []byte) error {
		switch num {
		case 1:
			var rp otlpProfResource
			err := rcvPB(b, func(num int, _ uint64, b []byte) error {
				switch num {
				case 1:
					return rcvPBAttrs(b, 1, &rp.Resource.Attributes)
				case 2:
					var sp otlpProfScope
					err := rcvPB(b, func(num int, _ uint64, b []byte) error {
						switch num {
						case 1:
							return rcvPBAttrs(b, 3, &sp.Scope.Attributes)
						case 2:
							p, err := otlpProfProtoProfile(b)
							sp.Profiles = append(sp.Profiles, p)
							return err
						}
						return nil
					})
					rp.ScopeProfiles = append(rp.ScopeProfiles, sp)
					return err
				}
				return nil
			})
			req.ResourceProfiles = append(req.ResourceProfiles, rp)
			return err
		case 2:
			return otlpProfProtoDict(b, &req.Dictionary)
		}
		return nil
	})
	return req, err
}

// otlpProfInt32s appends a repeated int32 field's values, packed or not.
func otlpProfInt32s(dst *[]int32, v uint64, b []byte) error {
	return ppVarints(v, b, func(x uint64) { *dst = append(*dst, int32(x)) })
}

// otlpProfProtoType decodes ValueType{type_strindex=1, unit_strindex=2}.
func otlpProfProtoType(b []byte) (t otlpProfType) {
	rcvPB(b, func(num int, v uint64, _ []byte) error {
		switch num {
		case 1:
			t.Type = int32(v)
		case 2:
			t.Unit = int32(v)
		}
		return nil
	})
	return t
}

// otlpProfProtoProfile decodes Profile{sample_type=1, samples=2: Sample{stack_index=1, values=2,
// attribute_indices=3, link_index=4, timestamps_unix_nano=5 fixed64}, time_unix_nano=3 fixed64, duration_nano=4,
// period_type=5, period=6, profile_id=7, dropped_attributes_count=8, original_payload_format=9,
// original_payload=10, attribute_indices=11}.
func otlpProfProtoProfile(b []byte) (p otlpProfile, err error) {
	err = rcvPB(b, func(num int, v uint64, b []byte) error {
		switch num {
		case 1:
			p.SampleType = otlpProfProtoType(b)
		case 2:
			var s otlpProfSample
			err := rcvPB(b, func(num int, v uint64, b []byte) error {
				switch num {
				case 1:
					s.Stack = int32(v)
				case 2:
					return ppVarints(v, b, func(x uint64) { s.Values = append(s.Values, profI64(x)) })
				case 3:
					return otlpProfInt32s(&s.Attributes, v, b)
				case 5:
					if b == nil {
						s.Timestamps = append(s.Timestamps, rcvU64(v))
					}
					for ; len(b) >= 8; b = b[8:] {
						s.Timestamps = append(s.Timestamps, rcvU64(binary.LittleEndian.Uint64(b)))
					}
				}
				return nil
			})
			p.Samples = append(p.Samples, s)
			return err
		case 3:
			p.TimeUnixNano = rcvU64(v)
		case 4:
			p.DurationNano = rcvU64(v)
		case 5:
			p.PeriodType = otlpProfProtoType(b)
		case 6:
			p.Period = profI64(v)
		case 9:
			p.OriginalFormat = string(b)
		case 10:
			p.OriginalPayload = b
		case 11:
			return otlpProfInt32s(&p.Attributes, v, b)
		}
		return nil
	})
	return p, err
}

// otlpProfProtoDict decodes ProfilesDictionary{mapping_table=1: Mapping{memory_start=1, memory_limit=2,
// file_offset=3, filename_strindex=4}, location_table=2: Location{mapping_index=1, address=2, lines=3:
// Line{function_index=1, line=2, column=3}}, function_table=3: Function{name_strindex=1, system_name_strindex=2,
// filename_strindex=3, start_line=4}, link_table=4, string_table=5, attribute_table=6: KeyValueAndUnit{
// key_strindex=1, value=2: AnyValue, unit_strindex=3}, stack_table=7: Stack{location_indices=1}}.
func otlpProfProtoDict(b []byte, d *otlpProfDict) error {
	return rcvPB(b, func(num int, _ uint64, b []byte) error {
		switch num {
		case 1:
			var m otlpProfMapping
			err := rcvPB(b, func(num int, v uint64, _ []byte) error {
				switch num {
				case 1:
					m.Start = rcvU64(v)
				case 2:
					m.Limit = rcvU64(v)
				case 3:
					m.Offset = rcvU64(v)
				case 4:
					m.File = int32(v)
				}
				return nil
			})
			d.Mappings = append(d.Mappings, m)
			return err
		case 2:
			var l otlpProfLocation
			err := rcvPB(b, func(num int, v uint64, b []byte) error {
				switch num {
				case 1:
					l.Mapping = int32(v)
				case 2:
					l.Address = rcvU64(v)
				case 3:
					var ln otlpProfLine
					err := rcvPB(b, func(num int, v uint64, _ []byte) error {
						switch num {
						case 1:
							ln.Function = int32(v)
						case 2:
							ln.Line = profI64(v)
						case 3:
							ln.Column = profI64(v)
						}
						return nil
					})
					l.Lines = append(l.Lines, ln)
					return err
				}
				return nil
			})
			d.Locations = append(d.Locations, l)
			return err
		case 3:
			var f otlpProfFunction
			err := rcvPB(b, func(num int, v uint64, _ []byte) error {
				switch num {
				case 1:
					f.Name = int32(v)
				case 2:
					f.System = int32(v)
				case 3:
					f.File = int32(v)
				case 4:
					f.Start = profI64(v)
				}
				return nil
			})
			d.Functions = append(d.Functions, f)
			return err
		case 5:
			d.Strings = append(d.Strings, string(b))
		case 6:
			var a otlpProfAttr
			err := rcvPB(b, func(num int, v uint64, b []byte) error {
				var err error
				switch num {
				case 1:
					a.Key = int32(v)
				case 2:
					a.Value.v, err = rcvPBAny(b, 0)
				case 3:
					a.Unit = int32(v)
				}
				return err
			})
			d.Attributes = append(d.Attributes, a)
			return err
		case 7:
			var s otlpProfStack
			err := rcvPB(b, func(num int, v uint64, b []byte) error {
				if num == 1 {
					return otlpProfInt32s(&s.Locations, v, b)
				}
				return nil
			})
			d.Stacks = append(d.Stacks, s)
			return err
		}
		return nil
	})
}
