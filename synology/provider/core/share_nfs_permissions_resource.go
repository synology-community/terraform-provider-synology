package core

import (
	"context"
	"errors"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
	"github.com/synology-community/go-synology/pkg/api"
)

// nfsShareNotFound is the error DSM returns when loading the NFS rules of a
// shared folder that does not exist.
const nfsShareNotFound = 2370

// nfsRule is one NFS rule of a shared folder, in the shape DSM loads and saves
// it, so the same struct serves the Terraform state and the API.
type nfsRule struct {
	Client         string            `tfsdk:"client"          json:"client"`
	Privilege      string            `tfsdk:"privilege"       json:"privilege"`
	RootSquash     string            `tfsdk:"root_squash"     json:"root_squash"`
	Async          bool              `tfsdk:"async"           json:"async"`
	Insecure       bool              `tfsdk:"insecure"        json:"insecure"`
	Crossmnt       bool              `tfsdk:"crossmnt"        json:"crossmnt"`
	SecurityFlavor nfsSecurityFlavor `tfsdk:"security_flavor" json:"security_flavor"`
}

type nfsSecurityFlavor struct {
	Sys               bool `tfsdk:"sys"                json:"sys"`
	Kerberos          bool `tfsdk:"kerberos"           json:"kerberos"`
	KerberosIntegrity bool `tfsdk:"kerberos_integrity" json:"kerberos_integrity"`
	KerberosPrivacy   bool `tfsdk:"kerberos_privacy"   json:"kerberos_privacy"`
}

type nfsRulesLoadRequest struct {
	ShareName string `url:"share_name"`
}

type nfsRulesSaveRequest struct {
	ShareName string    `url:"share_name"`
	Rule      []nfsRule `url:"rule,json"`
}

type nfsRulesResponse struct {
	Rule []nfsRule `json:"rule"`
}

func nfsSharePrivilegeMethod(method string) api.Method {
	return api.Method{
		API:            "SYNO.Core.FileServ.NFS.SharePrivilege",
		Version:        1,
		Method:         method,
		ErrorSummaries: api.GlobalErrors,
	}
}

type ShareNFSPermissionsResourceModel struct {
	Share types.String `tfsdk:"share"`
	Rules []nfsRule    `tfsdk:"rules"`
}

var (
	_ resource.Resource                = &ShareNFSPermissionsResource{}
	_ resource.ResourceWithImportState = &ShareNFSPermissionsResource{}
)

func NewShareNFSPermissionsResource() resource.Resource {
	return &ShareNFSPermissionsResource{}
}

type ShareNFSPermissionsResource struct {
	client synology.Api
}

func (p *ShareNFSPermissionsResource) load(ctx context.Context, share string) ([]nfsRule, error) {
	resp, err := api.Post[nfsRulesResponse](
		p.client, ctx, &nfsRulesLoadRequest{ShareName: share}, nfsSharePrivilegeMethod("load"),
	)
	if err != nil {
		return nil, err
	}
	return resp.Rule, nil
}

// save replaces the whole rule list of the share: DSM has no call that adds
// or removes a single rule.
func (p *ShareNFSPermissionsResource) save(
	ctx context.Context,
	share string,
	rules []nfsRule,
) error {
	if rules == nil {
		rules = []nfsRule{} // DSM expects [], not null, to clear the rules
	}
	_, err := api.Post[map[string]any](
		p.client,
		ctx,
		&nfsRulesSaveRequest{ShareName: share, Rule: rules},
		nfsSharePrivilegeMethod("save"),
	)
	return err
}

// Create implements resource.Resource.
func (p *ShareNFSPermissionsResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var data ShareNFSPermissionsResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	rules, err := p.saveAndLoad(ctx, data)
	if err != nil {
		resp.Diagnostics.AddError("Failed to save NFS rules", err.Error())
		return
	}
	data.Rules = rules
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// Read implements resource.Resource.
func (p *ShareNFSPermissionsResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	var share types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("share"), &share)...)
	if resp.Diagnostics.HasError() {
		return
	}

	rules, err := p.load(ctx, share.ValueString())
	if err != nil {
		var apiErr api.ApiError
		if errors.As(err, &apiErr) && apiErr.Code == nfsShareNotFound {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Failed to load NFS rules", err.Error())
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &ShareNFSPermissionsResourceModel{
		Share: share,
		Rules: rules,
	})...)
}

// Update implements resource.Resource.
func (p *ShareNFSPermissionsResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var data ShareNFSPermissionsResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	rules, err := p.saveAndLoad(ctx, data)
	if err != nil {
		resp.Diagnostics.AddError("Failed to save NFS rules", err.Error())
		return
	}
	data.Rules = rules
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// Delete implements resource.Resource.
func (p *ShareNFSPermissionsResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	var share types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("share"), &share)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := p.save(ctx, share.ValueString(), nil); err != nil {
		var apiErr api.ApiError
		if errors.As(err, &apiErr) && apiErr.Code == nfsShareNotFound {
			return
		}
		resp.Diagnostics.AddError("Failed to remove NFS rules", err.Error())
	}
}

// saveAndLoad saves the planned rules and returns the rules DSM reports back.
func (p *ShareNFSPermissionsResource) saveAndLoad(
	ctx context.Context,
	data ShareNFSPermissionsResourceModel,
) ([]nfsRule, error) {
	share := data.Share.ValueString()
	if err := p.save(ctx, share, data.Rules); err != nil {
		return nil, err
	}
	return p.load(ctx, share)
}

// Metadata implements resource.Resource.
func (p *ShareNFSPermissionsResource) Metadata(
	_ context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = buildName(req.ProviderTypeName, "share_nfs_permissions")
}

// Schema implements resource.Resource.
func (p *ShareNFSPermissionsResource) Schema(
	_ context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages the NFS rules of a shared folder " +
			"(Control Panel > Shared Folder > Edit > NFS Permissions).\n\n" +
			"The resource is authoritative: DSM saves the whole rule list at once, so applying " +
			"it replaces any rule of the shared folder that is not in `rules`, and destroying " +
			"it removes all of them. Import a shared folder's existing rules before managing them.",

		Attributes: map[string]schema.Attribute{
			"share": schema.StringAttribute{
				MarkdownDescription: "Name of the shared folder.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"rules": schema.ListNestedAttribute{
				MarkdownDescription: "NFS rules of the shared folder, in the order DSM lists them. " +
					"Reordering them is a change. Which rule applies to a client that matches " +
					"several is decided by the NFS server, which prefers a single host over a network.",
				Required: true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"client": schema.StringAttribute{
							MarkdownDescription: "Hostname, IP address, network in CIDR " +
								"notation or wildcard the rule applies to.",
							Required: true,
						},
						"privilege": schema.StringAttribute{
							MarkdownDescription: "`rw` (read/write) or `ro` (read only). " +
								"Defaults to `rw`.",
							Optional: true,
							Computed: true,
							Default:  stringdefault.StaticString("rw"),
							Validators: []validator.String{
								stringvalidator.OneOf("rw", "ro"),
							},
						},
						"root_squash": schema.StringAttribute{
							MarkdownDescription: "Squash: `root` (no mapping), `admin` or `guest` " +
								"(map root to admin or guest), `all_admin` or `all_guest` " +
								"(map all users to admin or guest). Defaults to `root`.",
							Optional: true,
							Computed: true,
							Default:  stringdefault.StaticString("root"),
							Validators: []validator.String{
								stringvalidator.OneOf(
									"root",
									"admin",
									"guest",
									"all_admin",
									"all_guest",
								),
							},
						},
						"async": schema.BoolAttribute{
							MarkdownDescription: "Enable asynchronous writes. Defaults to `true`.",
							Optional:            true,
							Computed:            true,
							Default:             booldefault.StaticBool(true),
						},
						"insecure": schema.BoolAttribute{
							MarkdownDescription: "Allow connections from non-privileged ports " +
								"(above 1023). Defaults to `false`.",
							Optional: true,
							Computed: true,
							Default:  booldefault.StaticBool(false),
						},
						"crossmnt": schema.BoolAttribute{
							MarkdownDescription: "Allow users to access mounted subfolders. " +
								"Defaults to `false`.",
							Optional: true,
							Computed: true,
							Default:  booldefault.StaticBool(false),
						},
						"security_flavor": schema.SingleNestedAttribute{
							MarkdownDescription: "Security flavors the client may use. " +
								"Defaults to `sys` (AUTH_SYS) only.",
							Optional: true,
							Computed: true,
							Default: objectdefault.StaticValue(types.ObjectValueMust(
								nfsSecurityFlavorTypes,
								map[string]attr.Value{
									"sys":                types.BoolValue(true),
									"kerberos":           types.BoolValue(false),
									"kerberos_integrity": types.BoolValue(false),
									"kerberos_privacy":   types.BoolValue(false),
								},
							)),
							Attributes: map[string]schema.Attribute{
								"sys": nfsSecurityFlavorAttribute("AUTH_SYS", true),
								"kerberos": nfsSecurityFlavorAttribute(
									"Kerberos authentication",
									false,
								),
								"kerberos_integrity": nfsSecurityFlavorAttribute(
									"Kerberos integrity",
									false,
								),
								"kerberos_privacy": nfsSecurityFlavorAttribute(
									"Kerberos privacy",
									false,
								),
							},
						},
					},
				},
			},
		},
	}
}

var nfsSecurityFlavorTypes = map[string]attr.Type{
	"sys":                types.BoolType,
	"kerberos":           types.BoolType,
	"kerberos_integrity": types.BoolType,
	"kerberos_privacy":   types.BoolType,
}

func nfsSecurityFlavorAttribute(name string, def bool) schema.BoolAttribute {
	return schema.BoolAttribute{
		MarkdownDescription: fmt.Sprintf("Allow %s. Defaults to `%t`.", name, def),
		Optional:            true,
		Computed:            true,
		Default:             booldefault.StaticBool(def),
	}
}

func (p *ShareNFSPermissionsResource) Configure(
	_ context.Context,
	req resource.ConfigureRequest,
	resp *resource.ConfigureResponse,
) {
	// Prevent panic if the provider has not been configured.
	if req.ProviderData == nil {
		return
	}

	client, ok := req.ProviderData.(synology.Api)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Resource Configure Type",
			fmt.Sprintf(
				"Expected client.Client, got: %T. Please report this issue to the provider developers.",
				req.ProviderData,
			),
		)
		return
	}

	p.client = client
}

// ImportState implements resource.ResourceWithImportState. The ID is the name
// of the shared folder; Read then loads its rules.
func (p *ShareNFSPermissionsResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	resource.ImportStatePassthroughID(ctx, path.Root("share"), req, resp)
}
