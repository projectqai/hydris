package moxgo

import (
	"strings"

	pb "github.com/projectqai/proto/go"
)

// pipelineTaxonomies are what a pipeline's taxonomy setting may say all it
// finds is, whatever the label.
var pipelineTaxonomies = map[string]func() *pb.ClassificationTaxonomy{
	"person": func() *pb.ClassificationTaxonomy {
		return &pb.ClassificationTaxonomy{Kind: &pb.ClassificationTaxonomy_Person{Person: &pb.PersonTaxonomy{}}}
	},
	"vehicle": func() *pb.ClassificationTaxonomy {
		return &pb.ClassificationTaxonomy{Kind: &pb.ClassificationTaxonomy_Vehicle{Vehicle: &pb.VehicleTaxonomy{}}}
	},
	"animal": func() *pb.ClassificationTaxonomy {
		return &pb.ClassificationTaxonomy{Kind: &pb.ClassificationTaxonomy_Animal{Animal: &pb.AnimalTaxonomy{}}}
	},
	"bird": func() *pb.ClassificationTaxonomy {
		return &pb.ClassificationTaxonomy{Kind: &pb.ClassificationTaxonomy_Animal{Animal: &pb.AnimalTaxonomy{
			Kind: &pb.AnimalTaxonomy_Air{Air: &pb.AnimalTaxonomyAir{Bird: &pb.AnimalTaxonomyBird{}}},
		}}}
	},
}

// taxonomyOf is how a pipeline classifies what it finds: as its taxonomy
// setting says, else by label (cocoTaxonomy).
func taxonomyOf(setting string) func(label string) *pb.ClassificationTaxonomy {
	if t, ok := pipelineTaxonomies[setting]; ok {
		return func(string) *pb.ClassificationTaxonomy { return t() }
	}
	return cocoTaxonomy
}

// cocoTaxonomy is the classification of an object moxgo's models label so (the
// labels of COCO, which YOLO models are trained on), or nil for one that
// is no track: people, vehicles and animals are; furniture, screens and
// plants a camera sees are not. The engine derives an object's symbol from
// it.
func cocoTaxonomy(label string) *pb.ClassificationTaxonomy {
	land := func(l *pb.VehicleTaxonomyLand) *pb.ClassificationTaxonomy {
		return &pb.ClassificationTaxonomy{Kind: &pb.ClassificationTaxonomy_Vehicle{Vehicle: &pb.VehicleTaxonomy{
			Domain: &pb.VehicleTaxonomy_Land{Land: l},
		}}}
	}
	wheeled := func(w *pb.VehicleTaxonomyMultiWheeled) *pb.ClassificationTaxonomy {
		return land(&pb.VehicleTaxonomyLand{Kind: &pb.VehicleTaxonomyLand_MultiWheeled{MultiWheeled: w}})
	}
	animal := func(a *pb.AnimalTaxonomy) *pb.ClassificationTaxonomy {
		return &pb.ClassificationTaxonomy{Kind: &pb.ClassificationTaxonomy_Animal{Animal: a}}
	}
	switch strings.ToLower(label) {
	case "person":
		return &pb.ClassificationTaxonomy{Kind: &pb.ClassificationTaxonomy_Person{Person: &pb.PersonTaxonomy{}}}
	case "bicycle", "motorcycle", "motorbike":
		return land(&pb.VehicleTaxonomyLand{Kind: &pb.VehicleTaxonomyLand_TwoWheeled{TwoWheeled: &pb.VehicleTaxonomyTwoWheeled{}}})
	case "car":
		return wheeled(&pb.VehicleTaxonomyMultiWheeled{Weight: &pb.VehicleTaxonomyMultiWheeled_Light{Light: &pb.VehicleTaxonomyMultiWheeledLight{}}})
	case "bus", "truck", "train":
		return wheeled(&pb.VehicleTaxonomyMultiWheeled{Weight: &pb.VehicleTaxonomyMultiWheeled_Heavy{Heavy: &pb.VehicleTaxonomyMultiWheeledHeavy{}}})
	case "airplane", "aeroplane":
		return &pb.ClassificationTaxonomy{Kind: &pb.ClassificationTaxonomy_Vehicle{Vehicle: &pb.VehicleTaxonomy{
			Domain: &pb.VehicleTaxonomy_Air{Air: &pb.VehicleTaxonomyAir{Kind: &pb.VehicleTaxonomyAir_FixedWing{FixedWing: &pb.VehicleTaxonomyAirFixedWing{}}}},
		}}}
	case "boat":
		return &pb.ClassificationTaxonomy{Kind: &pb.ClassificationTaxonomy_Vehicle{Vehicle: &pb.VehicleTaxonomy{
			Domain: &pb.VehicleTaxonomy_Sea{Sea: &pb.VehicleTaxonomySea{}},
		}}}
	case "bird":
		return animal(&pb.AnimalTaxonomy{Kind: &pb.AnimalTaxonomy_Air{Air: &pb.AnimalTaxonomyAir{Bird: &pb.AnimalTaxonomyBird{}}}})
	case "horse":
		return animal(&pb.AnimalTaxonomy{Kind: &pb.AnimalTaxonomy_Land{Land: &pb.AnimalTaxonomyLand{Horse: &pb.AnimalTaxonomyHorse{}}}})
	case "cat", "dog", "sheep", "cow", "elephant", "bear", "zebra", "giraffe":
		return animal(&pb.AnimalTaxonomy{Kind: &pb.AnimalTaxonomy_Land{Land: &pb.AnimalTaxonomyLand{}}})
	}
	return nil
}
