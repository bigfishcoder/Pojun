import org.apache.catalina.startup.Tomcat;
import java.io.File;

// 最小 JSP 容器：只为了验证 shellgen 生成的 jspenc 马能被 Tomcat 的 Jasper
// 真编译、真执行。生产不跑这个，它是测试脚手架。
public class JspRunner {
    public static void main(String[] args) throws Exception {
        int port = Integer.parseInt(args[0]);
        String docBase = new File(args[1]).getAbsolutePath();
        String baseDir = System.getProperty("java.io.tmpdir") + "/jsprun-" + port;
        Tomcat t = new Tomcat();
        t.setBaseDir(baseDir);
        t.setPort(port);
        t.getConnector();
        t.addWebapp("", docBase);
        t.start();
        System.out.println("JSPRUN_READY " + port);
        System.out.flush();
        t.getServer().await();
    }
}
