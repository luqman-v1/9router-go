package tokensaver

import (
	"strings"
	"testing"
)

// terraform apply output in the shape of terraform's documented plan-then-apply
// transcript (no terraform binary on the capture host): the resource-change
// list, the error payload and the apply summary must survive byte-identical.
const terraformApplyOkFixture = "Terraform used the selected providers to generate the following execution plan.\n" +
	"Resource actions are indicated with the following symbols:\n" +
	"  + create\n" +
	"\n" +
	"Terraform will perform the following actions:\n" +
	"\n" +
	"  # aws_instance.web will be created\n" +
	"  + resource \"aws_instance.web\" {\n" +
	"      + ami           = \"ami-0abc123def4567890\"\n" +
	"      + arn           = (known after apply)\n" +
	"      + instance_type = \"t3.micro\"\n" +
	"      + tags         = {\n" +
	"          + \"Name\" = \"web\"\n" +
	"        }\n" +
	"      + tags_all     = (known after apply)\n" +
	"    }\n" +
	"\n" +
	"Plan: 1 to add, 0 to change, 0 to destroy.\n" +
	"\n" +
	"Do you want to perform these actions?\n" +
	"  Terraform will perform the actions described above.\n" +
	"  Only 'yes' will be accepted to approve.\n" +
	"\n" +
	"  Enter a value: yes\n" +
	"\n" +
	"aws_instance.web: Creating...\n" +
	"aws_instance.web: Still creating... [id=i-0def4567890abcdef, 10s elapsed]\n" +
	"aws_instance.web: Creation complete after 15s [id=i-0def4567890abcdef]\n" +
	"\n" +
	"Apply complete! Resources: 1 added, 0 changed, 0 destroyed.\n"

// Apply with a provider error: the error payload and its source span stay.
const terraformApplyFailFixture = "Terraform used the selected providers to generate the following execution plan.\n" +
	"\n" +
	"Terraform will perform the following actions:\n" +
	"\n" +
	"  # aws_instance.web will be created\n" +
	"  + resource \"aws_instance.web\" {\n" +
	"      + ami           = \"ami-9999\"\n" +
	"      + instance_type = \"t3.micro\"\n" +
	"    }\n" +
	"\n" +
	"Plan: 1 to add, 0 to change, 0 to destroy.\n" +
	"\n" +
	"  Enter a value: yes\n" +
	"\n" +
	"aws_instance.web: Creating...\n" +
	"╷\n" +
	"│ Error: creating EC2 Instance: InvalidAMIID.NotFound: The image id 'ami-9999' does not exist\n" +
	"│ \n" +
	"│       with aws_instance.web,\n" +
	"│       on main.tf line 24, in resource \"aws_instance.web\":\n" +
	"│   23:   resource \"aws_instance.web\" {\n" +
	"│   24:     ami = \"ami-9999\"\n" +
	"│   25:   }\n" +
	"│ \n" +
	"╵\n"

func TestTerraformApplyFilterKeepsPlanAndSummary(t *testing.T) {
	got := rtkToolResult(t, "terraform apply -auto-approve", terraformApplyOkFixture)

	for _, want := range []string{
		"Terraform will perform the following actions:",
		"  # aws_instance.web will be created",
		"  + resource \"aws_instance.web\" {",
		"      + ami           = \"ami-0abc123def4567890\"\n",
		"      + instance_type = \"t3.micro\"\n",
		"Plan: 1 to add, 0 to change, 0 to destroy.\n",
		"Apply complete! Resources: 1 added, 0 changed, 0 destroyed.",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("plan/summary line was mangled or dropped:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	for _, noise := range []string{"Terraform used the selected providers", "Resource actions are indicated", "Still creating...", "Enter a value: yes"} {
		if strings.Contains(got, noise) {
			t.Fatalf("noise survived: %q\ngot:\n%s", noise, got)
		}
	}
	if rtkBodyLineCount(got) >= rtkBodyLineCount(terraformApplyOkFixture) {
		t.Fatalf("the filter did not shrink the body: %d lines in, %d lines out",
			rtkBodyLineCount(terraformApplyOkFixture), rtkBodyLineCount(got))
	}
}

func TestTerraformApplyFilterKeepsErrorPayload(t *testing.T) {
	got := rtkToolResult(t, "terraform apply -auto-approve", terraformApplyFailFixture)

	for _, want := range []string{
		"Error: creating EC2 Instance: InvalidAMIID.NotFound: The image id 'ami-9999' does not exist",
		"with aws_instance.web,",
		"on main.tf line 24, in resource \"aws_instance.web\":",
		"   24:     ami = \"ami-9999\"",
		"  # aws_instance.web will be created",
		"Plan: 1 to add, 0 to change, 0 to destroy.\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("error payload line was mangled or dropped:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	for _, noise := range []string{"Terraform used the selected providers", "Enter a value: yes", "Still creating"} {
		if strings.Contains(got, noise) {
			t.Fatalf("noise survived: %q\ngot:\n%s", noise, got)
		}
	}
}

// terraform plan keeps working: same family, same payload.
func TestTerraformPlanFilterStillKeepsPlan(t *testing.T) {
	in := "Refreshing state... [id=i-0def4567890abcdef]\n"
	for i := range 12 {
		in += "Refreshing state... [id=i-0feedbee" + itoa(i) + "]\n"
	}
	in += "Terraform will perform the following actions:\n" +
		"  # aws_instance.web will be updated in-place\n" +
		"  ~ resource \"aws_instance.web\" {\n" +
		"        instance_type = \"t3.small\"\n" +
		"    }\n" +
		"Plan: 0 to add, 1 to change, 0 to destroy.\n"
	got := rtkToolResult(t, "terraform plan", in)
	for _, want := range []string{
		"Terraform will perform the following actions:",
		"  # aws_instance.web will be updated in-place",
		"Plan: 0 to add, 1 to change, 0 to destroy.",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("plan payload line was mangled or dropped:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Refreshing state") {
		t.Fatalf("refresh noise survived:\n%s", got)
	}
}

// terraform output under other subcommands is arbitrary content.
func TestTerraformApplyFilterNoOpOnOtherSubcommands(t *testing.T) {
	in := "aws_instance.web = \"i-0def4567890abcdef\"\n"
	for i := range 12 {
		in += "key" + itoa(i) + " = \"value" + itoa(i) + "\"\n"
	}
	got := rtkToolResult(t, "terraform output", in)
	if got != in {
		t.Fatalf("output was rewritten.\ninput:\n%s\noutput:\n%s", in, got)
	}
}
