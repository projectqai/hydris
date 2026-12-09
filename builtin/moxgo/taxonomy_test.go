package moxgo

import (
	"testing"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestCOCOTaxonomy(t *testing.T) {
	for label, want := range map[string]string{
		"person": "person", "Person": "person", "car": "vehicle", "truck": "vehicle", "bicycle": "vehicle",
		"boat": "vehicle", "airplane": "vehicle", "dog": "animal", "bird": "animal", "horse": "animal",
	} {
		tax := cocoTaxonomy(label)
		if tax == nil {
			t.Fatalf("%s: no taxonomy", label)
		}
		got := ""
		switch {
		case tax.GetPerson() != nil:
			got = "person"
		case tax.GetVehicle() != nil:
			got = "vehicle"
		case tax.GetAnimal() != nil:
			got = "animal"
		}
		if got != want {
			t.Errorf("%s: %s, want %s", label, got, want)
		}
	}
	for _, label := range []string{"tv", "chair", "potted plant", "laptop", ""} {
		if cocoTaxonomy(label) != nil {
			t.Errorf("%s is no track", label)
		}
	}
}

// a pipeline's taxonomy setting classifies all it finds; unset, the label does
func TestPipelineTaxonomySetting(t *testing.T) {
	if got := taxonomyOf("bird")("Common Blackbird"); got.GetAnimal().GetAir().GetBird() == nil {
		t.Errorf("bird setting: %v", got)
	}
	if got := taxonomyOf("")("Common Blackbird"); got != nil {
		t.Errorf("unset, an unknown label: %v", got)
	}
	if got := taxonomyOf("")("person"); got.GetPerson() == nil {
		t.Errorf("unset, person: %v", got)
	}
	e := &pb.Entity{Config: &pb.ConfigurationComponent{Value: &structpb.Struct{Fields: map[string]*structpb.Value{
		"taxonomy": structpb.NewStringValue("dinosaur"),
	}}}}
	if _, err := parseConfig(e); err == nil {
		t.Error("an unknown taxonomy was taken")
	}
	e.Config.Value.Fields["taxonomy"] = structpb.NewStringValue(" Animal ")
	if c, err := parseConfig(e); err != nil || c.Taxonomy != "animal" {
		t.Errorf("parsed %q, %v", c.Taxonomy, err)
	}
}
