package providers

// The HuggingFace Inference Providers router image map (upstream
// open-sse/providers/registry/huggingface.js imageConfig.modelMap): a Hub model
// id resolves to the provider-resolved path the router forwards to. Every path
// here is fal-ai, which speaks its own JSON — see
// internal/handlers/media/hf_image.go. Only providers the router actually
// forwards to are listed (replicate, wavespeed and deepinfra reject router
// traffic).

// HFImageMapping is one modelMap entry. A bare path is text-to-image; an
// image-to-image entry carries the task and the field fal takes the source
// image in ("image_url" for FLUX.1 Kontext, "image_urls" otherwise).
type HFImageMapping struct {
	Path       string
	Task       string
	ImageField string
}

// HFImageMap maps Hub model ids to their router path. Mirrors upstream's table.
var HFImageMap = map[string]HFImageMapping{
	"black-forest-labs/FLUX.1-schnell":              {Path: "fal-ai/fal-ai/flux/schnell"},
	"black-forest-labs/FLUX.1-dev":                  {Path: "fal-ai/fal-ai/flux/dev"},
	"black-forest-labs/FLUX.1-Krea-dev":             {Path: "fal-ai/fal-ai/flux/krea"},
	"black-forest-labs/FLUX.1-Kontext-dev":          {Path: "fal-ai/fal-ai/flux-kontext/dev", Task: "image-to-image", ImageField: "image_url"},
	"black-forest-labs/FLUX.2-dev":                  {Path: "fal-ai/fal-ai/flux-2/edit", Task: "image-to-image"},
	"black-forest-labs/FLUX.2-klein-9B":             {Path: "fal-ai/fal-ai/flux-2/klein/9b/edit", Task: "image-to-image"},
	"black-forest-labs/FLUX.2-klein-4B":             {Path: "fal-ai/fal-ai/flux-2/klein/4b/distilled/edit", Task: "image-to-image"},
	"black-forest-labs/FLUX.2-klein-base-9B":        {Path: "fal-ai/fal-ai/flux-2/klein/9b/base/edit", Task: "image-to-image"},
	"black-forest-labs/FLUX.2-klein-base-4B":        {Path: "fal-ai/fal-ai/flux-2/klein/4b/base/edit", Task: "image-to-image"},
	"stabilityai/stable-diffusion-xl-base-1.0":      {Path: "fal-ai/fal-ai/fast-sdxl"},
	"stabilityai/stable-diffusion-3.5-large":        {Path: "fal-ai/fal-ai/stable-diffusion-v35-large"},
	"stabilityai/stable-diffusion-3.5-large-turbo":  {Path: "fal-ai/fal-ai/stable-diffusion-v35-large/turbo"},
	"Qwen/Qwen-Image":                               {Path: "fal-ai/fal-ai/qwen-image"},
	"Qwen/Qwen-Image-2512":                          {Path: "fal-ai/fal-ai/qwen-image-2512"},
	"Qwen/Qwen-Image-Edit":                          {Path: "fal-ai/fal-ai/qwen-image-edit", Task: "image-to-image"},
	"Qwen/Qwen-Image-Edit-2509":                     {Path: "fal-ai/fal-ai/qwen-image-edit-2509", Task: "image-to-image"},
	"Qwen/Qwen-Image-Edit-2511":                     {Path: "fal-ai/fal-ai/qwen-image-edit-plus", Task: "image-to-image"},
	"ideogram-ai/ideogram-4-fp8":                    {Path: "fal-ai/ideogram/v4"},
	"tencent/HunyuanImage-3.0":                      {Path: "fal-ai/fal-ai/hunyuan-image/v3/text-to-image"},
	"Tongyi-MAI/Z-Image-Turbo":                      {Path: "fal-ai/fal-ai/z-image/turbo"},
	"krea/Krea-2-Turbo":                             {Path: "fal-ai/fal-ai/krea-2/turbo"},
	"HiDream-ai/HiDream-I1-Fast":                    {Path: "fal-ai/fal-ai/hidream-i1-fast"},
	"playgroundai/playground-v2.5-1024px-aesthetic": {Path: "fal-ai/fal-ai/playground-v25"},
}

// HFImageMappingFor resolves a Hub model id to its router entry. A vendor-
// prefixed id ("huggingface/black-forest-labs/FLUX.1-dev") resolves on its
// suffix, the way resolution strips the prefix.
func HFImageMappingFor(model string) (HFImageMapping, bool) {
	if entry, ok := HFImageMap[model]; ok {
		return entry, true
	}
	for hubID, entry := range HFImageMap {
		if len(model) > len(hubID) && model[len(model)-len(hubID)-1] == '/' && model[len(model)-len(hubID):] == hubID {
			return entry, true
		}
	}
	return HFImageMapping{}, false
}

// HFImageEditField is the body field fal takes the source image in: the entry's
// own field, or image_urls.
func (m HFImageMapping) EditField() string {
	if m.ImageField != "" {
		return m.ImageField
	}
	return "image_urls"
}

// IsHFImageToImage reports whether the entry is an image-to-image model.
func (m HFImageMapping) IsImageToImage() bool { return m.Task == "image-to-image" }
