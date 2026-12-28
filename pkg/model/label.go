package model

import (
	"bytes"
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"stream.place/streamplace/pkg/comatproto"
)

type Label struct {
	// cid: Optionally, CID specifying the specific version of 'uri' resource this label applies to.
	Cid *string `json:"cid,omitempty" cborgen:"cid,omitempty" gorm:"column:cid"`
	// cts: Timestamp when this label was created.
	Cts time.Time `json:"cts" cborgen:"cts" gorm:"column:cts"`
	// exp: Timestamp at which this label expires (no longer applies).
	Exp time.Time `json:"exp,omitempty" cborgen:"exp,omitempty" gorm:"column:exp"`
	// neg: If true, this is a negation label, overwriting a previous label.
	Neg bool `json:"neg,omitempty" cborgen:"neg,omitempty" gorm:"column:neg"`
	// sig: Signature of dag-cbor encoded label.
	Sig []byte `json:"sig,omitempty" cborgen:"sig,omitempty" gorm:"column:sig"`
	// src: DID of the actor who created this label.
	Src string `json:"src" cborgen:"src" gorm:"primaryKey;column:src"`
	// uri: AT URI of the record, repository (account), or other resource that this label applies to.
	Uri string `json:"uri" cborgen:"uri" gorm:"primaryKey;column:uri;index"`
	// val: The short string name of the value or type of this label.
	Val string `json:"val" cborgen:"val" gorm:"primaryKey;column:val"`
	// ver: The AT Protocol version of the label object.
	Ver *int64 `json:"ver,omitempty" cborgen:"ver,omitempty" gorm:"column:ver"`

	Record  []byte `json:"record,omitempty" cborgen:"record,omitempty" gorm:"column:record"`
	RepoDID string `json:"repoDID,omitempty" cborgen:"repoDID,omitempty" gorm:"column:repo_did"`
}

func (m *DBModel) CreateLabel(label *Label) error {
	return m.DB.Clauses(clause.OnConflict{
		Columns: []clause.Column{
			{Name: "src"},
			{Name: "uri"},
			{Name: "val"},
		},
		Where:     clause.Where{Exprs: []clause.Expression{gorm.Expr("excluded.cts >= labels.cts")}},
		UpdateAll: true,
	}).Create(label).Error
}

func (m *DBModel) activeLabels(now time.Time) *gorm.DB {
	// The label firehose stores a missing expiration as the zero time.
	return m.DB.Model(&Label{}).Where("neg = ? AND (exp IS NULL OR exp = ? OR exp > ?)", false, time.Time{}, now.UTC())
}

func (m *DBModel) VerifiedAccounts(ctx context.Context, dids, labelers []string, now time.Time) ([]string, error) {
	if len(labelers) == 0 || len(dids) == 0 {
		return nil, nil
	}
	var verified []string
	err := m.activeLabels(now).WithContext(ctx).
		Where("uri IN ? AND src IN ? AND val = ?", dids, labelers, "verified").
		Distinct().Pluck("uri", &verified).Error
	return verified, err
}

func (m *DBModel) GetActiveLabels(uri string) ([]*comatproto.LabelDefs_Label, error) {
	var labels []Label
	err := m.activeLabels(time.Now()).Where("uri = ?", uri).Find(&labels).Error
	if err != nil {
		return nil, err
	}
	lexs := make([]*comatproto.LabelDefs_Label, len(labels))
	for i, l := range labels {
		lex, err := l.ToLexicon()
		if err != nil {
			return nil, err
		}
		lexs[i] = lex
	}
	return lexs, nil
}

func (l Label) ToLexicon() (*comatproto.LabelDefs_Label, error) {
	r := bytes.NewReader(l.Record)
	var lex comatproto.LabelDefs_Label
	err := lex.UnmarshalCBOR(r)
	if err != nil {
		return nil, err
	}
	return &lex, nil
}
