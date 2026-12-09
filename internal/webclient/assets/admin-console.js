"use strict";

// Management console for people, memberships, departments and administrator
// grants. Everything shown here is read back from the server after every write;
// no list is updated optimistically, because a rejected write must not leave a
// row on screen that the server never accepted.
window.AdminConsole = class {
  constructor(request, context, canOpen) {
    this.request = request; this.context = context; this.canOpen = canOpen;
    const el = id => document.getElementById(`admin-console-${id}`);
    this.entry = el("open"); this.dialog = el("dialog"); this.closeButton = el("close"); this.label = el("context");
    this.searchForm = el("search-form"); this.query = el("query"); this.search = el("search"); this.searchRefresh = el("search-refresh");
    this.searchHint = el("search-hint"); this.people = el("people");
    this.organizationsRefresh = el("organizations-refresh"); this.organizationsHint = el("organizations-hint");
    this.createOrganization = el("create-organization"); this.membershipOrganization = el("membership-organization");
    this.grantScope = el("grant-scope"); this.departmentCreateOrganization = el("department-create-organization");
    this.departmentsOrganization = el("departments-organization");
    this.createForm = el("create-form"); this.createEmployee = el("create-employee"); this.createName = el("create-name");
    this.createTitle = el("create-title"); this.createPassword = el("create-password"); this.createSubmit = el("create-submit"); this.createHint = el("create-hint");
    this.person = el("person"); this.personRefresh = el("person-refresh"); this.personHint = el("person-hint"); this.memberships = el("memberships");
    this.statusTarget = el("status-target"); this.statusApply = el("status-apply"); this.statusHint = el("status-hint");
    this.passwordInput = el("password-input"); this.passwordSubmit = el("password-submit");
    this.credentialDisable = el("credential-disable"); this.passwordHint = el("password-hint");
    this.membershipForm = el("membership-form"); this.membershipTitle = el("membership-title"); this.membershipSubmit = el("membership-submit"); this.membershipHint = el("membership-hint");
    this.grants = el("grants"); this.grantsRefresh = el("grants-refresh"); this.grantsHint = el("grants-hint");
    this.grantRole = el("grant-role"); this.grantSubmit = el("grant-submit"); this.grantHint = el("grant-hint");
    this.departments = el("departments"); this.departmentsRefresh = el("departments-refresh"); this.departmentsHint = el("departments-hint");
    this.departmentCreateForm = el("department-create-form"); this.departmentCreateCode = el("department-create-code");
    this.departmentCreateName = el("department-create-name"); this.departmentCreateParent = el("department-create-parent");
    this.departmentCreateSubmit = el("department-create-submit"); this.departmentCreateHint = el("department-create-hint");
    this.departmentAction = el("department-action"); this.departmentDisable = el("department-disable");
    this.departmentEnable = el("department-enable"); this.departmentActionHint = el("department-action-hint");
    this.identities = el("identities"); this.identitiesRefresh = el("identities-refresh"); this.identityHint = el("identity-hint");
    this.identityIssuer = el("identity-issuer"); this.identitySubject = el("identity-subject"); this.identityBind = el("identity-bind");
    this.identityAction = el("identity-action"); this.identityDisable = el("identity-disable"); this.identityEnable = el("identity-enable");
    this.allowed = false; this.identityKey = ""; this.epoch = 0; this.busy = false;
    this.personID = ""; this.membershipID = ""; this.membershipOrganizationID = ""; this.departmentOrganizationID = "";
    this.searchResults = []; this.organizations = []; this.personStatus = ""; this.serials = new Map();
    const encoder = new TextEncoder();
    this.byteLength = value => encoder.encode(value).length;
    this.entry.addEventListener("click", () => this.open());
    this.closeButton.addEventListener("click", () => this.close());
    this.dialog.addEventListener("cancel", event => { event.preventDefault(); this.close(); });
    this.dialog.addEventListener("close", () => { if (!this.dialog.open) this.reset(true); });
    this.searchForm.addEventListener("submit", event => { event.preventDefault(); this.searchPeople(); });
    this.searchRefresh.addEventListener("click", () => this.searchPeople());
    this.organizationsRefresh.addEventListener("click", () => this.loadOrganizations());
    this.createForm.addEventListener("submit", event => { event.preventDefault(); this.createUser(); });
    this.personRefresh.addEventListener("click", () => this.selectPerson(this.personID));
    this.statusApply.addEventListener("click", () => this.changeStatus());
    this.passwordSubmit.addEventListener("click", () => this.resetPassword());
    this.credentialDisable.addEventListener("click", () => this.disableCredential());
    this.membershipForm.addEventListener("submit", event => { event.preventDefault(); this.assignMembership(); });
    this.grantsRefresh.addEventListener("click", () => this.loadGrants());
    this.grantRole.addEventListener("change", () => this.update());
    this.grantSubmit.addEventListener("click", () => this.grantRoleToMembership());
    this.departmentsRefresh.addEventListener("click", () => this.loadDepartments());
    this.departmentsOrganization.addEventListener("change", () => { this.departmentOrganizationID = this.departmentsOrganization.value; this.loadDepartments(); });
    this.departmentCreateForm.addEventListener("submit", event => { event.preventDefault(); this.createDepartment(); });
    this.departmentDisable.addEventListener("click", () => this.actOnDepartment("disable"));
    this.departmentEnable.addEventListener("click", () => this.actOnDepartment("enable"));
    this.identitiesRefresh.addEventListener("click", () => this.loadIdentities());
    this.identityBind.addEventListener("click", () => this.bindIdentity());
    this.identityDisable.addEventListener("click", () => this.actOnIdentity("identity:disable"));
    this.identityEnable.addEventListener("click", () => this.actOnIdentity("identity:enable"));
    this.update();
  }

  // Enumerations mirror internal/access. The server stays the final judge; these
  // only stop an obviously wrong request before it is sent.
  static get NEXT_STATUS() { return Object.freeze({ active: Object.freeze(["frozen", "departed"]), frozen: Object.freeze(["active", "departed"]), departed: Object.freeze([]) }); }
  static get STATUS_LABEL() { return Object.freeze({ active: "在职", frozen: "已冻结", departed: "已离职" }); }
  static get ROLE_LABEL() { return Object.freeze({ group_admin: "集团管理员", organization_admin: "组织管理员" }); }

  reset(clearPerson = false) {
    this.epoch++; this.busy = false; this.serials.clear();
    this.searchHint.textContent = ""; this.people.replaceChildren(); this.searchResults = [];
    this.createHint.textContent = ""; this.createEmployee.value = ""; this.createName.value = "";
    this.createTitle.value = ""; this.createPassword.value = "";
    this.passwordHint.textContent = ""; this.passwordInput.value = "";
    this.statusHint.textContent = ""; this.membershipHint.textContent = ""; this.grantHint.textContent = "";
    this.departmentsHint.textContent = ""; this.departmentCreateHint.textContent = "";
    this.departmentActionHint.textContent = ""; this.identityHint.textContent = ""; this.organizationsHint.textContent = "";
    this.identityIssuer.value = ""; this.identitySubject.value = ""; this.membershipTitle.value = "";
    if (clearPerson) this.clearPerson();
    this.update();
  }

  clearPerson() {
    this.personID = ""; this.membershipID = ""; this.membershipOrganizationID = ""; this.departmentOrganizationID = "";
    this.personStatus = "";
    this.person.replaceChildren(); this.memberships.replaceChildren(); this.grants.replaceChildren(); this.departments.replaceChildren();
  }

  close() { this.reset(true); if (this.dialog.open) this.dialog.close(); }

  contextChanged() {
    const identity = this.context().identityKey;
    if (identity !== this.identityKey) { this.identityKey = identity; this.allowed = false; this.close(); }
  }

  setAccess(allowed) {
    this.allowed = allowed && !!this.identityKey;
    if (!this.allowed) this.close(); else this.update();
  }

  guard(key) {
    const serial = (this.serials.get(key) || 0) + 1;
    this.serials.set(key, serial);
    const epoch = this.epoch, identity = this.context().identityKey;
    return () => epoch === this.epoch && this.allowed && !this.busy && this.dialog.open &&
      this.serials.get(key) === serial && !!identity && identity === this.context().identityKey;
  }

  describe(error) {
    if (error.stale) return "";
    if (!error.status || error.status >= 500) return "服务暂时不可用，请稍后重试；本次操作是否生效请以重新读取的结果为准。";
    const table = {
      employee_no_taken: "工号已被占用，请换一个工号后再提交。",
      department_code_taken: "该组织下已存在同编号部门，请换一个部门编号。",
      subject_taken: "该外部身份已绑定到其他人员，请先核对既有绑定。",
      conflict: "与当前状态冲突：可能是任职或部门区间重叠、目标已停用，或撤销了本集团最后一个集团管理员。",
      invalid_request: "请求内容不符合要求，请检查必填项与长度上限。",
      invalid_search: "查找条件无效：关键词 1～100 字，返回条数 1～50。",
      password_too_short: "口令不足 10 字节，请加长后重试。",
      invalid_identity: "当前任职已失效，请重新选择任职。",
      invalid_id: "编号格式不是 UUID，请重新选择。",
      invalid_query: "该读取接口不接受查询参数，请刷新页面后重试。",
      unexpected_body: "该操作不接受请求体，请刷新页面后重试。",
      method_not_allowed: "该路径不接受此方法，请刷新页面后重试。",
      not_found: "目标不在你的管理范围内，或已不存在。",
    };
    if (table[error.code]) return table[error.code];
    return error.status === 403 ? "权限已失效或该资源不在你的管理范围内。" : error.status === 404 ? "目标不在你的管理范围内，或已不存在。" : "请求被拒绝，请核对后重试。";
  }

  fill(select, items, placeholder) {
    const previous = select.value;
    select.replaceChildren();
    const first = document.createElement("option");
    first.value = ""; first.textContent = placeholder;
    select.append(first);
    for (const item of items) {
      const option = document.createElement("option");
      option.value = item.value; option.textContent = item.label;
      select.append(option);
    }
    select.value = items.some(item => item.value === previous) ? previous : "";
  }

  card(title, entries) {
    const item = document.createElement("li"); item.className = "audit-record-card retention-record-card";
    const heading = document.createElement("strong"); heading.textContent = title;
    const details = document.createElement("dl");
    for (const [label, value] of entries) {
      const term = document.createElement("dt"); term.textContent = label;
      const detail = document.createElement("dd"); detail.textContent = value;
      details.append(term, detail);
    }
    item.append(heading, details);
    return item;
  }

  when(value) {
    const time = Date.parse(value);
    return Number.isFinite(time) ? new Date(time).toLocaleString("zh-CN", { hour12: false }) : String(value ?? "");
  }

  update() {
    this.entry.classList.toggle("hidden", !this.allowed);
    const ready = this.allowed && !this.busy;
    for (const control of [this.query, this.search, this.searchRefresh, this.organizationsRefresh, this.createOrganization,
      this.createEmployee, this.createName, this.createTitle, this.createPassword, this.createSubmit, this.personRefresh,
      this.statusTarget, this.statusApply, this.passwordInput, this.passwordSubmit, this.credentialDisable,
      this.membershipOrganization, this.membershipTitle, this.membershipSubmit, this.grantsRefresh, this.grantRole,
      this.grantScope, this.grantSubmit, this.departmentsOrganization, this.departmentsRefresh, this.departmentCreateOrganization,
      this.departmentCreateCode, this.departmentCreateName, this.departmentCreateParent, this.departmentCreateSubmit,
      this.departmentAction, this.departmentDisable, this.departmentEnable, this.identitiesRefresh, this.identityIssuer,
      this.identitySubject, this.identityBind, this.identityAction, this.identityDisable, this.identityEnable]) {
      control.disabled = !ready;
    }
    this.statusTarget.replaceChildren();
    if (this.person && this.personStatus) {
      const option = document.createElement("option");
      option.value = ""; option.textContent = "选择目标状态";
      this.statusTarget.append(option);
      for (const status of window.AdminConsole.NEXT_STATUS[this.personStatus] || []) {
        const next = document.createElement("option");
        next.value = status; next.textContent = window.AdminConsole.STATUS_LABEL[status];
        this.statusTarget.append(next);
      }
      this.statusApply.disabled = !ready;
    }
    this.statusApply.disabled = !ready || !this.statusTarget.value;
    this.grantSubmit.disabled = !ready || !this.membershipID || !this.grantRole.value ||
      (this.grantRole.value === "organization_admin" && !this.grantScope.value);
    const department = this.departmentAction.value;
    this.departmentDisable.disabled = !ready || !department || department === "disabled";
    this.departmentEnable.disabled = !ready || !department || department === "active";
    this.identityDisable.disabled = !ready || !this.identityAction.value;
    this.identityEnable.disabled = !ready || !this.identityAction.value;
  }

  open() {
    if (!this.canOpen() || !this.allowed) return;
    if (!this.dialog.open) this.dialog.showModal();
    const current = this.context();
    this.label.textContent = `当前集团（租户）：${current.tenantId} · 操作任职：${current.membershipId}`;
    this.reset();
    this.loadOrganizations();
  }

  async loadOrganizations() {
    if (!this.allowed || this.dialog.open === false) return;
    const isCurrent = this.guard("organizations");
    this.organizationsHint.textContent = "正在读取组织列表…";
    try {
      const page = await this.request("/api/v1/admin/directory/organizations", { signal: AbortSignal.timeout(15000) });
      if (!isCurrent()) return;
      if (!page || !Array.isArray(page.organizations) || typeof page.truncated !== "boolean" || page.organizations.length > 200) throw new Error("invalid organizations page");
      for (const organization of page.organizations) {
        if (!organization || typeof organization.id !== "string" || !/^[0-9a-f-]{36}$/i.test(organization.id) ||
            typeof organization.code !== "string" || typeof organization.name !== "string" ||
            !["active", "disabled"].includes(organization.status) ||
            (organization.parent_id !== undefined && typeof organization.parent_id !== "string")) throw new Error("invalid organization row");
      }
      this.organizations = page.organizations.map(organization => ({ id: organization.id, name: organization.name }));
      const options = this.organizations.map(organization => ({ value: organization.id, label: `${organization.name}（${organization.id}）` }));
      this.fill(this.createOrganization, options, "请选择所属组织");
      this.fill(this.membershipOrganization, options, "请选择组织");
      this.fill(this.grantScope, options, "请选择授权范围组织");
      this.fill(this.departmentCreateOrganization, options, "请选择组织");
      this.fill(this.departmentsOrganization, options, "请选择组织");
      this.organizationsHint.textContent = `已读取 ${this.organizations.length} 个组织` +
        (page.truncated ? "；已达 200 条上限，此列表不代表全部组织。" : "。");
      this.loadDepartments();
    } catch (error) {
      if (!isCurrent() || error.stale) return;
      this.organizations = [];
      this.clearPerson();
      if (error.status === 403 || error.status === 404) { this.allowed = false; this.organizationsHint.textContent = "权限已失效，已清空管理台；请联系集团管理员核查。"; }
      else this.organizationsHint.textContent = this.describe(error) || "组织列表读取失败。";
    } finally { if (isCurrent()) this.update(); }
  }

  async searchPeople() {
    if (!this.allowed || !this.dialog.open) return;
    const query = this.query.value.trim();
    if (!query || [...query].length > 100) { this.searchHint.textContent = "请输入 1～100 字的查找关键词。"; return; }
    const isCurrent = this.guard("people");
    this.searchHint.textContent = "正在查找人员…";
    try {
      const params = new URLSearchParams({ q: query, limit: "20" });
      const page = await this.request(`/api/v1/admin/users?${params}`, { signal: AbortSignal.timeout(15000) });
      if (!isCurrent()) return;
      if (!page || !Array.isArray(page.people) || typeof page.has_more !== "boolean" || page.people.length > 50) throw new Error("invalid people page");
      for (const person of page.people) {
        if (!person || typeof person.id !== "string" || !/^[0-9a-f-]{36}$/i.test(person.id) ||
            typeof person.employee_no !== "string" || typeof person.display_name !== "string") throw new Error("invalid person row");
      }
      this.searchResults = page.people;
      this.renderPeople();
      this.searchHint.textContent = page.people.length
        ? `匹配到 ${page.people.length} 人` + (page.has_more ? "，还有更多结果，请补充关键词。" : "，已全部列出。")
        : "没有匹配的人员。";
    } catch (error) {
      if (!isCurrent() || error.stale) return;
      this.searchResults = []; this.people.replaceChildren();
      this.searchHint.textContent = this.describe(error) || "人员查找失败。";
    }
  }

  renderPeople() {
    this.people.replaceChildren();
    for (const person of this.searchResults) {
      const item = this.card(`${person.display_name} · ${person.employee_no}`, []);
      const action = document.createElement("button");
      action.type = "button"; action.className = "secondary-button"; action.textContent = "打开此人";
      action.addEventListener("click", () => this.selectPerson(person.id));
      item.append(action);
      this.people.append(item);
    }
  }

  async selectPerson(userID) {
    if (!this.allowed || !this.dialog.open || !userID) return;
    const isCurrent = this.guard("person");
    this.personHint.textContent = "正在读取人员详情…";
    this.clearPerson();
    try {
      const person = await this.request(`/api/v1/admin/users/${encodeURIComponent(userID)}`, { signal: AbortSignal.timeout(15000) });
      if (!isCurrent()) return;
      if (!person || typeof person.id !== "string" || !/^[0-9a-f-]{36}$/i.test(person.id) ||
          typeof person.display_name !== "string" || !["active", "frozen", "departed"].includes(person.status) ||
          !Array.isArray(person.memberships) || person.memberships.length > 200) throw new Error("invalid person detail");
      for (const membership of person.memberships) {
        if (!membership || typeof membership.id !== "string" || !/^[0-9a-f-]{36}$/i.test(membership.id) ||
            typeof membership.organization_id !== "string" || typeof membership.organization_name !== "string" ||
            typeof membership.title !== "string" || typeof membership.is_primary !== "boolean" ||
            !Array.isArray(membership.departments) || membership.departments.length > 200) throw new Error("invalid membership row");
        for (const department of membership.departments) {
          if (!department || typeof department.id !== "string" || !/^[0-9a-f-]{36}$/i.test(department.id) || typeof department.name !== "string") throw new Error("invalid department row");
        }
      }
      this.personID = person.id; this.personStatus = person.status;
      this.renderPerson(person);
      this.personHint.textContent = "详情来自服务器当前状态；每次写操作后都会重新读取。";
      await this.loadIdentities(isCurrent);
    } catch (error) {
      if (!isCurrent() || error.stale) return;
      this.clearPerson(); this.personStatus = "";
      if (error.status === 403 || error.status === 404) { this.allowed = false; this.personHint.textContent = "权限已失效或该人员不在你的管理范围内，已清空管理台。"; }
      else this.personHint.textContent = this.describe(error) || "人员详情读取失败。";
    } finally { if (isCurrent()) this.update(); }
  }

  renderPerson(person) {
    this.person.replaceChildren();
    this.person.append(this.card(`${person.display_name}（${person.id}）`, [
      ["状态", window.AdminConsole.STATUS_LABEL[person.status] || person.status],
      ["任职条数", String(person.memberships.length)],
    ]));
    this.memberships.replaceChildren();
    for (const membership of person.memberships) {
      const departments = membership.departments.length
        ? membership.departments.map(department => `${department.name}`).join("、")
        : "未挂载部门";
      const item = this.card(`${membership.organization_name}${membership.is_primary ? "（主职）" : ""}`, [
        ["任职 ID", membership.id], ["组织 ID", membership.organization_id], ["职务", membership.title], ["部门", departments],
      ]);
      const action = document.createElement("button");
      action.type = "button"; action.className = "secondary-button"; action.textContent = "以此任职操作授权与部门";
      action.addEventListener("click", () => this.selectMembership(membership));
      item.append(action);
      this.memberships.append(item);
    }
    this.update();
  }

  selectMembership(membership) {
    if (!this.allowed || !this.personID) return;
    this.membershipID = membership.id;
    this.membershipOrganizationID = membership.organization_id;
    this.departmentOrganizationID = membership.organization_id;
    this.fill(this.departmentsOrganization, this.organizations.map(organization => ({ value: organization.id, label: organization.name })), "请选择组织");
    this.departmentsOrganization.value = membership.organization_id;
    this.membershipHint.textContent = `已选择任职 ${membership.id}，可在下方管理授权与部门。`;
    this.loadGrants();
    this.loadDepartments();
    this.update();
  }

  async changeStatus() {
    const status = this.statusTarget.value;
    if (!this.personID || !status || !(window.AdminConsole.NEXT_STATUS[this.personStatus] || []).includes(status)) {
      this.statusHint.textContent = "请选择一个合法的目标状态。离职是终态，不可撤销。"; return;
    }
    await this.write(`/api/v1/admin/users/${encodeURIComponent(this.personID)}`, "PATCH", { status }, this.statusHint, "状态已更新。");
  }

  async resetPassword() {
    const password = this.passwordInput.value;
    if (!this.personID) { this.passwordHint.textContent = "请先打开一位人员。"; return; }
    if (this.byteLength(password) < 10) { this.passwordHint.textContent = "口令不足 10 字节。"; return; }
    await this.write(`/api/v1/admin/users/${encodeURIComponent(this.personID)}/password`, "POST", { password }, this.passwordHint, "口令已重设；本页不会保存或回显它。");
  }

  async disableCredential() {
    if (!this.personID) { this.passwordHint.textContent = "请先打开一位人员。"; return; }
    await this.write(`/api/v1/admin/users/${encodeURIComponent(this.personID)}/credential:disable`, "POST", null, this.passwordHint, "口令凭据已停用；该人员需重设口令后才能登录。");
  }

  async createUser() {
    const organization = this.createOrganization.value;
    const employee = this.createEmployee.value.trim(), name = this.createName.value.trim(), title = this.createTitle.value.trim();
    if (!organization || !employee || !name || !title) { this.createHint.textContent = "组织、工号、姓名与职务均为必填。"; return; }
    if (this.byteLength(employee) > 128 || [...name].length > 200 || [...title].length > 100) { this.createHint.textContent = "长度超限：工号 128 字节，姓名 200 字，职务 100 字。"; return; }
    const password = this.createPassword.value;
    if (password && this.byteLength(password) < 10) { this.createHint.textContent = "初始口令留空则不建口令凭据；填写时不得少于 10 字节。"; return; }
    await this.write("/api/v1/admin/users", "POST",
      { organization_id: organization, employee_no: employee, display_name: name, title, initial_password: password },
      this.createHint, "人员已创建；初始口令不会再次显示。", () => { this.createPassword.value = ""; this.searchPeople(); });
  }

  async assignMembership() {
    const organization = this.membershipOrganization.value, title = this.membershipTitle.value.trim();
    if (!this.personID || !organization || !title) { this.membershipHint.textContent = "请先打开一位人员，并填写组织与职务。"; return; }
    if ([...title].length > 100) { this.membershipHint.textContent = "职务不得超过 100 字。"; return; }
    await this.write("/api/v1/admin/memberships", "POST",
      { user_id: this.personID, organization_id: organization, title }, this.membershipHint, "任职已新增。");
  }

  async grantRoleToMembership() {
    const role = this.grantRole.value, scope = this.grantScope.value;
    if (!this.membershipID || !role) { this.grantHint.textContent = "请先选择一条任职与角色。"; return; }
    if (role === "organization_admin" && !scope) { this.grantHint.textContent = "组织管理员必须指定授权范围组织。"; return; }
    if (role === "group_admin" && scope) { this.grantHint.textContent = "集团管理员作用于全集团，不得指定范围组织。"; return; }
    await this.write("/api/v1/admin/grants", "POST",
      { membership_id: this.membershipID, role, scope_organization_id: scope }, this.grantHint, "授权已登记。");
  }

  async revokeGrant(grantID) {
    if (!grantID) { this.grantHint.textContent = "未取到授权编号。"; return; }
    await this.write(`/api/v1/admin/grants/${encodeURIComponent(grantID)}:revoke`, "POST", null, this.grantHint,
      "授权已撤销；撤销不可在本页恢复。");
  }

  async createDepartment() {
    const organization = this.departmentCreateOrganization.value, code = this.departmentCreateCode.value.trim(), name = this.departmentCreateName.value.trim();
    if (!organization || !code || !name) { this.departmentCreateHint.textContent = "组织、部门编号与名称均为必填。"; return; }
    if (this.byteLength(code) > 64 || [...name].length > 200) { this.departmentCreateHint.textContent = "长度超限：编号 64 字节，名称 200 字。"; return; }
    const parent = this.departmentCreateParent.value.trim(), payload = { code, name };
    if (parent) {
      if (!/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(parent)) {
        this.departmentCreateHint.textContent = "上级部门须填写完整 UUID，或留空表示顶级部门。"; return;
      }
      payload.parent_id = parent;
    }
    await this.write(`/api/v1/admin/organizations/${encodeURIComponent(organization)}/departments`, "POST",
      payload, this.departmentCreateHint, "部门已创建。", () => { this.departmentCreateParent.value = ""; });
  }

  async actOnDepartment(action) {
    const id = this.departmentAction.value;
    if (!id) { this.departmentActionHint.textContent = "请先选择部门。"; return; }
    const note = action === "disable"
      ? "停用已提交。部门仍有未结束的挂载时服务器会拒绝，需先结束挂载。"
      : "启用已提交。";
    await this.write(`/api/v1/admin/departments/${encodeURIComponent(id)}:${action}`, "POST", null, this.departmentActionHint, note);
  }

  async bindIdentity() {
    const issuer = this.identityIssuer.value.trim(), subject = this.identitySubject.value.trim();
    if (!this.personID || !issuer || !subject) { this.identityHint.textContent = "请先打开一位人员，并填写签发方与主体标识。"; return; }
    await this.write(`/api/v1/admin/users/${encodeURIComponent(this.personID)}/identities`, "POST",
      { issuer, subject }, this.identityHint, "外部身份已绑定。");
  }

  async actOnIdentity(action) {
    const value = this.identityAction.value;
    if (!value) { this.identityHint.textContent = "请先选择一条外部身份。"; return; }
    const [issuer, subject] = value.split("\u0000");
    await this.write(`/api/v1/admin/users/${encodeURIComponent(this.personID)}/${action}`, "POST",
      { issuer, subject }, this.identityHint, action === "identity:disable" ? "外部身份已停用。" : "外部身份已启用。");
  }

  // Every write re-reads the affected lists instead of editing the page in place.
  // An ambiguous outcome is reported as such rather than claimed as success.
  async write(path, method, payload, hint, success, after) {
    if (!this.allowed || this.busy) return;
    const isCurrent = this.guard("write");
    this.busy = true; hint.textContent = "正在提交，请等待服务器确认…"; this.update();
    let accepted = false;
    try {
      const options = { method, signal: AbortSignal.timeout(15000) };
      if (payload !== null) { options.headers = { "Content-Type": "application/json" }; options.body = JSON.stringify(payload); }
      await this.request(path, options);
      if (!isCurrent()) return;
      hint.textContent = success;
      if (after) after();
      accepted = true;
    } catch (error) {
      if (!isCurrent() || error.stale) return;
      if ([400, 403, 404, 409].includes(error.status)) hint.textContent = this.describe(error) || "请求被拒绝。";
      else hint.textContent = "结果待确认：服务未明确应答。请重新读取列表核对，不要重复提交。";
      if (error.status === 403 || error.status === 404) { this.allowed = false; this.reset(true); }
    } finally {
      this.busy = false;
      if (isCurrent() || this.dialog.open) this.update();
    }
    // The busy flag has to be cleared first: the read-back guards on it, and a
    // rejected write must never leave a stale row on screen.
    if (accepted && this.personID) await this.selectPerson(this.personID);
  }

  async loadGrants() {
    if (!this.allowed || !this.membershipID) { this.grantsHint.textContent = "请先在上方选择一条任职。"; return; }
    const isCurrent = this.guard("grants");
    this.grantsHint.textContent = "正在读取授权…";
    try {
      const page = await this.request(`/api/v1/admin/directory/memberships/${encodeURIComponent(this.membershipID)}/grants`, { signal: AbortSignal.timeout(15000) });
      if (!isCurrent()) return;
      if (!page || !Array.isArray(page.grants) || typeof page.truncated !== "boolean" || page.grants.length > 200) throw new Error("invalid grants page");
      for (const grant of page.grants) {
        if (!grant || typeof grant.id !== "string" || !/^[0-9a-f-]{36}$/i.test(grant.id) ||
            typeof grant.membership_id !== "string" || typeof grant.membership_organization_id !== "string" ||
            !["group_admin", "organization_admin"].includes(grant.role) || !["active", "revoked"].includes(grant.status) ||
            (grant.scope_organization_id !== undefined && typeof grant.scope_organization_id !== "string") ||
            !Number.isFinite(Date.parse(grant.effective_from))) throw new Error("invalid grant row");
      }
      this.grants.replaceChildren();
      for (const grant of page.grants) {
        const item = this.card(`${window.AdminConsole.ROLE_LABEL[grant.role] || grant.role} · ${grant.status === "active" ? "生效中" : "已撤销"}`, [
          ["授权 ID", grant.id], ["任职 ID", grant.membership_id], ["任职所属组织", grant.membership_organization_id],
          ["范围组织", grant.scope_organization_id || "全集团"],
          ["生效起", this.when(grant.effective_from)], ["生效止", grant.effective_to ? this.when(grant.effective_to) : "未设置"],
        ]);
        if (grant.status === "active") {
          const revoke = document.createElement("button");
          revoke.type = "button"; revoke.className = "secondary-button"; revoke.textContent = "撤销此授权";
          revoke.addEventListener("click", () => this.revokeGrant(grant.id));
          item.append(revoke);
        }
        this.grants.append(item);
      }
      this.grantsHint.textContent = page.grants.length
        ? `该任职共有 ${page.grants.length} 条授权记录` + (page.truncated ? "；已达 200 条上限，此列表不代表全部。" : "。")
        : "该任职暂无授权记录。";
    } catch (error) {
      if (!isCurrent() || error.stale) return;
      this.grants.replaceChildren();
      if (error.status === 403 || error.status === 404) { this.allowed = false; this.grantsHint.textContent = "权限已失效，已清空授权列表。"; }
      else this.grantsHint.textContent = this.describe(error) || "授权读取失败。";
    } finally { if (isCurrent()) this.update(); }
  }

  async loadDepartments() {
    if (!this.allowed) return;
    const organization = this.departmentsOrganization.value;
    if (!organization) { this.departments.replaceChildren(); this.departmentActionHint.textContent = ""; return; }
    const isCurrent = this.guard("departments");
    this.departmentsHint.textContent = "正在读取部门…";
    try {
      const page = await this.request(`/api/v1/admin/directory/organizations/${encodeURIComponent(organization)}/departments`, { signal: AbortSignal.timeout(15000) });
      if (!isCurrent()) return;
      if (!page || !Array.isArray(page.departments) || typeof page.truncated !== "boolean" || page.departments.length > 200) throw new Error("invalid departments page");
      for (const department of page.departments) {
        if (!department || typeof department.id !== "string" || !/^[0-9a-f-]{36}$/i.test(department.id) ||
            typeof department.code !== "string" || typeof department.name !== "string" || !["active", "disabled"].includes(department.status) ||
            (department.parent_id !== undefined && typeof department.parent_id !== "string")) throw new Error("invalid department row");
      }
      this.departmentOrganizationID = organization;
      this.departments.replaceChildren();
      const options = [];
      for (const department of page.departments) {
        this.departments.append(this.card(`${department.name} · ${department.code}`, [
          ["部门 ID", department.id], ["状态", department.status === "active" ? "启用" : "已停用"],
          ["上级部门", department.parent_id || "无"],
        ]));
        options.push({ value: `${department.id}\u0000${department.status}`, label: `${department.name}（${department.code}，${department.status === "active" ? "启用" : "已停用"}）` });
      }
      this.fill(this.departmentAction, options, "请选择部门");
      this.departmentsHint.textContent = page.departments.length
        ? `该组织共有 ${page.departments.length} 个可见部门` + (page.truncated ? "；已达 200 条上限，此列表不代表全部部门。" : "。")
        : "该组织暂无可见部门。";
    } catch (error) {
      if (!isCurrent() || error.stale) return;
      this.departments.replaceChildren(); this.fill(this.departmentAction, [], "请选择部门");
      if (error.status === 403 || error.status === 404) { this.allowed = false; this.departmentsHint.textContent = "权限已失效或该组织不在你的管理范围内，已清空部门列表。"; }
      else this.departmentsHint.textContent = this.describe(error) || "部门读取失败。";
    } finally { if (isCurrent()) this.update(); }
  }

  async loadIdentities(isCurrentParent) {
    if (!this.allowed || !this.personID) return;
    const isCurrent = isCurrentParent || this.guard("identities");
    this.identityHint.textContent = "正在读取外部身份…";
    try {
      const page = await this.request(`/api/v1/admin/users/${encodeURIComponent(this.personID)}/identities`, { signal: AbortSignal.timeout(15000) });
      if (!isCurrent()) return;
      if (!page || !Array.isArray(page.identities) || page.identities.length > 200) throw new Error("invalid identities page");
      for (const identity of page.identities) {
        if (!identity || typeof identity.issuer !== "string" || typeof identity.subject !== "string" ||
            !["active", "disabled"].includes(identity.status) || !Number.isFinite(Date.parse(identity.created_at))) throw new Error("invalid identity row");
      }
      this.identities.replaceChildren();
      const options = [];
      for (const identity of page.identities) {
        this.identities.append(this.card(identity.issuer, [
          ["主体标识", identity.subject], ["状态", identity.status === "active" ? "启用" : "已停用"],
          ["绑定时间", this.when(identity.created_at)],
        ]));
        options.push({ value: `${identity.issuer}\u0000${identity.subject}`, label: `${identity.issuer} · ${identity.subject}（${identity.status === "active" ? "启用" : "已停用"}）` });
      }
      this.fill(this.identityAction, options, "请选择外部身份");
      this.identityHint.textContent = page.identities.length ? `已绑定 ${page.identities.length} 个外部身份。` : "尚未绑定外部身份。";
    } catch (error) {
      if (!isCurrent() || error.stale) return;
      this.identities.replaceChildren(); this.fill(this.identityAction, [], "请选择外部身份");
      if (error.status === 403 || error.status === 404) { this.allowed = false; this.identityHint.textContent = "权限已失效，已清空外部身份列表。"; }
      else this.identityHint.textContent = this.describe(error) || "外部身份读取失败。";
    } finally { if (isCurrent()) this.update(); }
  }
};