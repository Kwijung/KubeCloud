import { Link, Navigate, Route, Routes } from "react-router-dom";
import { lastProjectId, Layout, projectPath } from "./app/Layout";
import { useProjects } from "./app/queries";
import { RequireSession, useSession } from "./app/session";
import { useI18n } from "./i18n";
import { Cluster } from "./pages/admin/Cluster";
import { MachineTypes } from "./pages/admin/MachineTypes";
import { ProjectDetail } from "./pages/admin/ProjectDetail";
import { Projects } from "./pages/admin/Projects";
import { PublicImages } from "./pages/admin/PublicImages";
import { Users } from "./pages/admin/Users";
import { ContainerCreate } from "./pages/ContainerCreate";
import { ContainerDetail } from "./pages/ContainerDetail";
import { ContainerConsoleWindow } from "./pages/ContainerConsole";
import { Containers } from "./pages/Containers";
import { Dashboard } from "./pages/Dashboard";
import { FloatingIPs } from "./pages/FloatingIPs";
import { Images } from "./pages/Images";
import { LoadBalancerCreate } from "./pages/LoadBalancerCreate";
import { LoadBalancerDetail } from "./pages/LoadBalancerDetail";
import { LoadBalancerListenerEdit } from "./pages/LoadBalancerListenerEdit";
import { LoadBalancers } from "./pages/LoadBalancers";
import { Login } from "./pages/Login";
import { PasswordChange } from "./pages/PasswordChange";
import { SecurityGroupDetail } from "./pages/SecurityGroupDetail";
import { SecurityGroupRuleAdd } from "./pages/SecurityGroupRuleAdd";
import { SecurityGroups } from "./pages/SecurityGroups";
import { Subnets } from "./pages/Subnets";
import { ConsoleWindow } from "./pages/VMConsole";
import { VMCreate } from "./pages/VMCreate";
import { VPCCreate } from "./pages/VPCCreate";
import { VMDetail } from "./pages/VMDetail";
import { VMList } from "./pages/VMList";
import { VPCDetail } from "./pages/VPCDetail";
import { VPCList } from "./pages/VPCList";
import { SnapshotDetail } from "./pages/SnapshotDetail";
import { SnapshotList } from "./pages/SnapshotList";
import { VolumeDetail } from "./pages/VolumeDetail";
import { VolumeList } from "./pages/VolumeList";
import { Alert, Button, Empty, Spinner } from "./ui";

export function App() {
  return (
    <Routes>
      <Route path="/login" element={<Login />} />
      <Route element={<RequireSession />}>
        <Route path="/password" element={<PasswordChange />} />
        {/* The console in its own window, outside the project layout. */}
        <Route path="/console/:projectId/:vmId" element={<ConsoleWindow />} />
        <Route path="/container-console/:projectId/:containerId" element={<ContainerConsoleWindow />} />
        <Route path="/projects/:projectId" element={<Layout />}>
          <Route index element={<Dashboard />} />
          <Route path="vms" element={<VMList />} />
          <Route path="vms/new" element={<VMCreate />} />
          <Route path="vms/:vmId" element={<VMDetail />} />
          <Route path="vms/:vmId/:tab" element={<VMDetail />} />
          <Route path="containers" element={<Containers />} />
          <Route path="containers/new" element={<ContainerCreate />} />
          <Route path="containers/:containerId" element={<ContainerDetail />} />
          <Route path="containers/:containerId/:tab" element={<ContainerDetail />} />
          <Route path="images" element={<Images />} />
          <Route path="vpcs" element={<VPCList />} />
          <Route path="vpcs/new" element={<VPCCreate />} />
          <Route path="vpcs/:networkId" element={<VPCDetail />} />
          <Route path="subnets" element={<Subnets />} />
          <Route path="security-groups" element={<SecurityGroups />} />
          <Route path="security-groups/:groupId" element={<SecurityGroupDetail />} />
          <Route path="security-groups/:groupId/rules/new" element={<SecurityGroupRuleAdd />} />
          <Route path="floating-ips" element={<FloatingIPs />} />
          <Route path="load-balancers" element={<LoadBalancers />} />
          <Route path="load-balancers/new" element={<LoadBalancerCreate />} />
          <Route path="load-balancers/:loadBalancerId" element={<LoadBalancerDetail />} />
          <Route path="load-balancers/:loadBalancerId/listeners/new" element={<LoadBalancerListenerEdit />} />
          <Route path="load-balancers/:loadBalancerId/listeners/:port" element={<LoadBalancerListenerEdit />} />
          <Route path="volumes" element={<VolumeList />} />
          <Route path="volumes/:volumeId" element={<VolumeDetail />} />
          <Route path="snapshots" element={<SnapshotList />} />
          <Route path="snapshots/:snapshotId" element={<SnapshotDetail />} />
          <Route path="*" element={<NotFound />} />
        </Route>
        <Route path="/admin" element={<Layout />}>
          <Route index element={<Navigate to="cluster" replace />} />
          <Route path="cluster" element={<Cluster />} />
          <Route path="machine-types" element={<MachineTypes />} />
          <Route path="images" element={<PublicImages />} />
          <Route path="projects" element={<Projects />} />
          <Route path="projects/:projectId" element={<ProjectDetail />} />
          <Route path="users" element={<Users />} />
          <Route path="*" element={<NotFound />} />
        </Route>
        <Route element={<Layout />}>
          <Route path="*" element={<Home />} />
        </Route>
      </Route>
    </Routes>
  );
}

// Home sends the visitor to the dashboard of the last project they used, or the first project.
function Home() {
  const { t, errorText } = useI18n();
  const projects = useProjects();
  const { role } = useSession();
  if (projects.isLoading) {
    return <Empty title={<Spinner label={t.loading} />} />;
  }
  if (projects.isError) {
    return (
      <div style={{ padding: 32 }}>
        <Alert tone="error" action={<Button onClick={() => projects.refetch()}>{t.refresh}</Button>}>
          {errorText(projects.error)}
        </Alert>
      </div>
    );
  }
  const remembered = lastProjectId();
  const project = projects.data?.find((item) => item.id === remembered) ?? projects.data?.[0];
  if (!project) {
    return role === "admin" ? (
      <Empty title={t.prjEmpty}>
        <Link to="/admin/projects">{t.navProjects}</Link>
      </Empty>
    ) : (
      <Empty title={t.noProjects} />
    );
  }
  return <Navigate to={projectPath(project.id)} replace />;
}

function NotFound() {
  const { t } = useI18n();
  return <Empty title={t.notFound} />;
}
